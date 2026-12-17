package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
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
	if err := applyGooseMigrations(ctx, pool); err != nil {
		return err
	}
	return applyRiverMigrations(ctx, pool, logger)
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
