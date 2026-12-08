// Package migrations applies the hand-written SQL files in migrations/.
//
// There is deliberately no migration library. The ordering rules are small
// enough to own, and the runner needs one guarantee generic tools do not give
// us: a single session-level advisory lock held on one dedicated connection for
// the whole run, so two deploys can never race.
package migrations

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// advisoryLockKey is the session lock every migrate process takes before it
// touches schema_migrations. It is fixed and shared, so a second process blocks
// instead of applying the same file twice.
const advisoryLockKey int64 = 73110001

var migrationNameRE = regexp.MustCompile(`^(\d{4})_[a-z0-9]+(?:_[a-z0-9]+)*\.sql$`)

const noTransactionDirective = "-- migrate:no-transaction"

// wantsNoTransaction reports whether the file opted out of the per-file
// transaction. Only the first line counts.
func wantsNoTransaction(sql string) bool {
	line := sql
	if i := strings.IndexByte(sql, '\n'); i >= 0 {
		line = sql[:i]
	}
	return strings.TrimSpace(line) == noTransactionDirective
}

// splitStatements cuts a no-transaction file at semicolons so each statement
// runs on its own. A multi-statement simple query is an implicit transaction,
// and CREATE INDEX CONCURRENTLY cannot run inside one. Line comments are
// skipped first, because a semicolon inside a comment is not a separator.
func splitStatements(sql string) []string {
	var out []string
	var b strings.Builder
	inComment := false
	for i := 0; i < len(sql); i++ {
		c := sql[i]
		if inComment {
			if c == '\n' {
				inComment = false
				b.WriteByte(c)
			}
			continue
		}
		if c == '-' && i+1 < len(sql) && sql[i+1] == '-' {
			inComment = true
			i++
			continue
		}
		b.WriteByte(c)
		if c == ';' {
			stmt := strings.TrimSpace(b.String())
			if stmt != "" {
				out = append(out, stmt)
			}
			b.Reset()
		}
	}
	if rest := strings.TrimSpace(b.String()); rest != "" {
		out = append(out, rest)
	}
	return out
}

// Migration is one validated file on disk.
type Migration struct {
	Version  int
	Filename string
	SQL      string
}

// VersionString is what goes into schema_migrations.version. Only the number is
// stored: renaming a file must not make the runner apply it again.
func (m Migration) VersionString() string {
	return fmt.Sprintf("%04d", m.Version)
}

// Load reads dir, validates every .sql filename, sorts by version and refuses
// anything that is not a gap-free sequence starting at 0001.
func Load(dir string) ([]Migration, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read migrations dir: %w", err)
	}

	out := make([]Migration, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".sql") {
			continue
		}

		match := migrationNameRE.FindStringSubmatch(name)
		if match == nil {
			return nil, fmt.Errorf("invalid migration filename %q: want NNNN_lower_snake.sql", name)
		}
		version, err := strconv.Atoi(match[1])
		if err != nil || version == 0 {
			return nil, fmt.Errorf("invalid migration version in %q", name)
		}

		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		out = append(out, Migration{Version: version, Filename: name, SQL: string(body)})
	}

	if len(out) == 0 {
		return nil, fmt.Errorf("no migrations found in %s", dir)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	for i, m := range out {
		want := i + 1
		if m.Version != want {
			return nil, fmt.Errorf("migrations must be sequential from 0001: expected %04d, found %04d (%s)", want, m.Version, m.Filename)
		}
	}

	return out, nil
}

// Runner applies migrations over one dedicated connection.
type Runner struct {
	conn *pgx.Conn
	log  *slog.Logger
}

// Open dials a single connection. A pool would hand the advisory lock back to a
// different session and the lock would silently disappear, so this is a *pgx.Conn
// on purpose.
func Open(ctx context.Context, databaseURL string, log *slog.Logger) (*Runner, error) {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	return &Runner{conn: conn, log: log}, nil
}

// Close releases the connection and, with it, any lock still held.
func (r *Runner) Close(ctx context.Context) error {
	return r.conn.Close(ctx)
}

// Up applies every migration that schema_migrations does not already list and
// returns how many were applied.
//
// Each file runs as one batch inside its own transaction: a failure leaves the
// database exactly as it was before that file and no version row is written.
// A file whose first line is -- migrate:no-transaction is the exception: its
// statements run one by one on the dedicated connection, so a failure can leave
// a partial file. There is no lock_timeout and no statement_timeout.
func (r *Runner) Up(ctx context.Context, dir string) (int, error) {
	files, err := Load(dir)
	if err != nil {
		return 0, err
	}

	const createTable = `CREATE TABLE IF NOT EXISTS schema_migrations (
    version    text PRIMARY KEY,
    applied_at timestamptz NOT NULL DEFAULT now()
)`
	if _, err := r.conn.Exec(ctx, createTable); err != nil {
		return 0, fmt.Errorf("create schema_migrations: %w", err)
	}

	if _, err := r.conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, advisoryLockKey); err != nil {
		return 0, fmt.Errorf("acquire advisory lock: %w", err)
	}
	defer r.unlock(ctx)

	applied, err := r.applied(ctx)
	if err != nil {
		return 0, err
	}

	count := 0
	for _, m := range files {
		if _, ok := applied[m.VersionString()]; ok {
			continue
		}
		if err := r.apply(ctx, m); err != nil {
			return count, fmt.Errorf("%s: %w", m.Filename, err)
		}
		count++
	}

	return count, nil
}

func (r *Runner) unlock(ctx context.Context) {
	// The unlock must still run when the caller's context is already cancelled.
	if _, err := r.conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, advisoryLockKey); err != nil {
		r.log.Warn("release migration lock", "err", err)
	}
}

func (r *Runner) applied(ctx context.Context) (map[string]struct{}, error) {
	rows, err := r.conn.Query(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	defer rows.Close()

	out := make(map[string]struct{})
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			return nil, err
		}
		out[version] = struct{}{}
	}
	return out, rows.Err()
}

func (r *Runner) apply(ctx context.Context, m Migration) error {
	if wantsNoTransaction(m.SQL) {
		for _, stmt := range splitStatements(m.SQL) {
			if _, err := r.conn.Exec(ctx, stmt); err != nil {
				return err
			}
		}
		if _, err := r.conn.Exec(ctx,
			`INSERT INTO schema_migrations (version) VALUES ($1)`, m.VersionString()); err != nil {
			return err
		}
		r.log.Info("migration applied outside a transaction",
			"version", m.VersionString(), "file", m.Filename)
		return nil
	}

	tx, err := r.conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, m.SQL); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO schema_migrations (version) VALUES ($1)`, m.VersionString()); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}

	r.log.Info("migration applied", "version", m.VersionString(), "file", m.Filename)
	return nil
}
