package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/core/db"
)

const poolCloseTimeout = time.Second

// openDatabase returns a pool to a database that answers; close it with closeOrAbandon.
func openDatabase(ctx context.Context, url string) (*pgxpool.Pool, error) {
	pool, err := db.Connect(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := db.Check(ctx, pool); err != nil {
		closeOrAbandon(pool)
		return nil, fmt.Errorf("open database: %w", err)
	}
	return pool, nil
}

// closeOrAbandon does not wait for a query that River never cancels, such as a fetch behind a lock on river_job, nor
// the 15 seconds that pgx gives a database that stopped answering, nor the minute it gives the connections of
// pool_min_conns: the process is about to end, and its connections with it.
func closeOrAbandon(pool *pgxpool.Pool) {
	closed := make(chan struct{})
	go func() {
		pool.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(poolCloseTimeout):
	}
}
