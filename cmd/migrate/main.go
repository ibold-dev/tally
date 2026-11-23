// tally-migrate applies the SQL files in migrations/.
//
// This binary must never serve HTTP. It exists to run one command inside the
// deploy pipeline and then exit, with a non-zero status if anything failed.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/iboldorg/tally/internal/migrations"
)

const usageText = `usage: tally-migrate up [flags]

flags:
  --dir string           directory holding NNNN_lower_snake.sql files (default "./migrations")
  --database-url string  postgres connection string (defaults to $DATABASE_URL)

example:
  tally-migrate up --dir ./migrations --database-url "$DATABASE_URL"
`

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	if err := run(context.Background(), os.Args[1:], logger); err != nil {
		logger.Error("migration failed", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, logger *slog.Logger) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usageText)
		return errors.New("a command is required")
	}

	switch args[0] {
	case "up":
		return up(ctx, args[1:], logger)
	case "help", "-h", "--help":
		fmt.Fprint(os.Stdout, usageText)
		return nil
	default:
		fmt.Fprint(os.Stderr, usageText)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func up(ctx context.Context, args []string, logger *slog.Logger) error {
	flags := flag.NewFlagSet("up", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	dir := flags.String("dir", "./migrations", "directory holding NNNN_lower_snake.sql files")
	databaseURL := flags.String("database-url", os.Getenv("DATABASE_URL"), "postgres connection string")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *databaseURL == "" {
		return errors.New("--database-url or DATABASE_URL is required")
	}

	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	runner, err := migrations.Open(ctx, *databaseURL, logger)
	if err != nil {
		return err
	}
	defer func() { _ = runner.Close(context.WithoutCancel(ctx)) }()

	applied, err := runner.Up(ctx, *dir)
	if err != nil {
		return err
	}

	logger.Info("migrations complete", "applied", applied, "dir", *dir)
	return nil
}
