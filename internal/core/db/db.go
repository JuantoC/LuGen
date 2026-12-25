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
	"invalid database url: check the port, the parameters after the ? and the PG* environment variables; " +
		"special characters must be percent-encoded: & as %26, = as %3D, % as %25",
)

// Connect builds a pool without dialing; Check tells whether the database answers.
func Connect(ctx context.Context, url string) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(url)
	if err != nil || !hasOnlyKnownParameters(config.ConnConfig.RuntimeParams) {
		return nil, ErrInvalidURL
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("create database pool: %w", err)
	}
	return pool, nil
}

// hasOnlyKnownParameters stops what pgx would send to the server as a session parameter, and the server name in its
// error: with an unescaped & and =, that is a piece of the password.
func hasOnlyKnownParameters(params map[string]string) bool {
	for name := range params {
		if !isKnownParameter(name) {
			return false
		}
	}
	return true
}

func isKnownParameter(name string) bool {
	switch name {
	case "application_name", "client_encoding", "lock_timeout", "options", "search_path", "statement_timeout", "timezone":
		return true
	}
	return false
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
