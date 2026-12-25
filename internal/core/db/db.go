// Package db connects to Postgres and holds the embedded migrations.
package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const checkTimeout = 5 * time.Second

// ErrInvalidURL replaces the error of pgx, which masks the password only on a best-effort basis and carries the
// whole URL.
var ErrInvalidURL = errors.New(
	"invalid database url: check the parameters after the ? and the PG* environment variables; " +
		"special characters must be percent-encoded: & as %26, = as %3D, % as %25",
)

// Connect builds a pool without dialing; Check tells whether the database answers.
func Connect(ctx context.Context, url string) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, ErrInvalidURL
	}
	return pool, nil
}

// Check dials outside the pool: a pool that runs out of time drops the cause of each address it tried.
func Check(ctx context.Context, pool *pgxpool.Pool) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	if err != nil {
		return fmt.Errorf("ping database: %w", err)
	}
	defer conn.Close(ctx)
	return nil
}
