package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
)

const (
	// migrationLockKey is "LuGen" in ASCII.
	migrationLockKey           int64 = 328385127790
	migrationLockRetryInterval       = 200 * time.Millisecond
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// NewMigrator closing the provider closes its *sql.DB, not the pool.
func NewMigrator(pool *pgxpool.Pool) (*goose.Provider, error) {
	migrations, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		return nil, fmt.Errorf("open embedded migrations: %w", err)
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations)
	if err != nil {
		return nil, fmt.Errorf("create migrator: %w", errors.Join(err, sqlDB.Close()))
	}
	return provider, nil
}

// Migrate applies the goose migrations before River's, so a goose failure leaves the River tables untouched.
func Migrate(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	lock, err := acquireMigrationLock(ctx, pool)
	if err != nil {
		return err
	}
	// Closing the session releases the lock, even if ctx is already canceled.
	defer lock.Close(ctx)
	if err := applyGooseMigrations(ctx, pool); err != nil {
		return err
	}
	return applyRiverMigrations(ctx, pool, logger)
}

// acquireMigrationLock dials outside the pool: a pool of one connection would have none left to migrate with.
func acquireMigrationLock(ctx context.Context, pool *pgxpool.Pool) (*pgx.Conn, error) {
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	if err != nil {
		return nil, fmt.Errorf("connect for the migration lock: %w", err)
	}
	if err := waitForMigrationLock(ctx, conn); err != nil {
		return nil, fmt.Errorf("acquire the migration lock: %w", errors.Join(err, conn.Close(ctx)))
	}
	return conn, nil
}

// waitForMigrationLock polls: a session blocked in pg_advisory_lock keeps a snapshot that stalls CREATE INDEX CONCURRENTLY.
func waitForMigrationLock(ctx context.Context, conn *pgx.Conn) error {
	for ctx.Err() == nil {
		var locked bool
		err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1::bigint)", migrationLockKey).Scan(&locked)
		if err != nil {
			return fmt.Errorf("try the lock: %w", err)
		}
		if locked {
			return nil
		}
		pause(ctx, migrationLockRetryInterval)
	}
	return fmt.Errorf("lock not granted: %w", ctx.Err())
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func applyGooseMigrations(ctx context.Context, pool *pgxpool.Pool) error {
	provider, err := NewMigrator(pool)
	if err != nil {
		return fmt.Errorf("apply goose migrations: %w", err)
	}
	_, upErr := provider.Up(ctx)
	if err := errors.Join(upErr, provider.Close()); err != nil {
		return fmt.Errorf("apply goose migrations: %w", err)
	}
	return nil
}

func applyRiverMigrations(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	migrator, err := rivermigrate.New(riverpgxv5.New(pool), &rivermigrate.Config{Logger: logger})
	if err != nil {
		return fmt.Errorf("create river migrator: %w", err)
	}
	if _, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("apply river migrations: %w", err)
	}
	return nil
}
