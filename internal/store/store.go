// Package store owns every SQL statement in the service. Nothing outside this
// package knows a table name, which is the only reason invariant 4 is checkable
// by reading nine functions instead of every handler.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/iboldorg/tally/internal/config"
)

// ErrNotFound is returned when a row does not exist, or exists for a different
// tenant. Handlers map it to 404 and never to 403: confirming that another
// tenant's invoice exists is itself a leak.
var ErrNotFound = errors.New("not found")

// Store is the only way the API touches Postgres or Redis.
type Store struct {
	pool *pgxpool.Pool
	rdb  *redis.Client
}

// New builds the pool and the Redis client and fails fast if either dependency
// is unreachable, so a broken deploy dies before it serves traffic.
func New(ctx context.Context, cfg config.Config) (*Store, error) {
	poolCfg, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	// Production is one 2 vCPU / 4 GB host with a single Postgres instance. A
	// larger pool only buys context switching and lock contention.
	poolCfg.MaxConns = 8
	poolCfg.MinConns = 2
	poolCfg.MaxConnLifetime = 30 * time.Minute
	poolCfg.MaxConnIdleTime = 5 * time.Minute
	poolCfg.HealthCheckPeriod = time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}

	redisOpts, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("parse redis url: %w", err)
	}
	rdb := redis.NewClient(redisOpts)

	s := &Store{pool: pool, rdb: rdb}

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.Ready(pingCtx); err != nil {
		_ = rdb.Close()
		pool.Close()
		return nil, fmt.Errorf("startup dependency check: %w", err)
	}

	return s, nil
}

// Close releases both clients. Safe to call once, from main.
func (s *Store) Close() {
	_ = s.rdb.Close()
	s.pool.Close()
}

// Ready is what /readyz asks for: both dependencies answer, right now.
func (s *Store) Ready(ctx context.Context) error {
	if err := s.PingPostgres(ctx); err != nil {
		return fmt.Errorf("postgres: %w", err)
	}
	if err := s.PingRedis(ctx); err != nil {
		return fmt.Errorf("redis: %w", err)
	}
	return nil
}

func (s *Store) PingPostgres(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *Store) PingRedis(ctx context.Context) error { return s.rdb.Ping(ctx).Err() }

func (s *Store) withTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
