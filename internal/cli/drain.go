package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/spf13/cobra"

	"github.com/JuantoC/LuGen/internal/core/db"
	"github.com/JuantoC/LuGen/internal/core/queue"
	"github.com/JuantoC/LuGen/internal/stages/dummy"
)

const (
	drainTimeout     = 5 * time.Minute
	poolCloseTimeout = time.Second
)

func newDrainCmd(deps Deps) *cobra.Command {
	return &cobra.Command{
		Use:       "drain <stage>",
		Short:     "Process every pending job of a stage and exit",
		ValidArgs: []string{"dummy"},
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		RunE:      deps.runDrain,
	}
}

func (d Deps) runDrain(cmd *cobra.Command, args []string) error {
	cmd.SilenceErrors = true
	if d.ConfigErr != nil {
		reportConfigErrors(cmd.ErrOrStderr(), d.ConfigErr)
		return d.ConfigErr
	}
	pool, err := openDatabase(cmd.Context(), d.Config.DatabaseURL)
	if err != nil {
		return reportDrain(cmd, args[0], queue.Result{}, err)
	}
	defer closeOrAbandon(pool)
	ctx, cancel := context.WithTimeout(cmd.Context(), drainTimeout)
	defer cancel()
	// River rescues stuck jobs of every queue and discards those of an unregistered kind: every stage goes here.
	workers := river.NewWorkers()
	river.AddWorker(workers, dummy.NewWorker(pool))
	// River only logs that it cannot fetch jobs or elect a leader, and stderr has room for a single line.
	var riverError lastRecord
	logger := slog.New(slog.NewTextHandler(&riverError, &slog.HandlerOptions{Level: slog.LevelError}))
	result, err := queue.Drain(ctx, pool, dummy.QueueName, workers, logger)
	return reportDrain(cmd, args[0], result, riverError.explain(err))
}

// lastRecord is atomic because River may still log after an interrupted drain.
type lastRecord struct {
	text atomic.Pointer[string]
}

func (l *lastRecord) Write(record []byte) (int, error) {
	text := strings.TrimSpace(string(record))
	l.text.Store(&text)
	return len(record), nil
}

// explain leaves ErrJobsFailed as it is: it already has the cause.
func (l *lastRecord) explain(err error) error {
	text := l.text.Load()
	if err == nil || errors.Is(err, queue.ErrJobsFailed) || text == nil {
		return err
	}
	return fmt.Errorf("%w (last River error: %s)", err, *text)
}

func openDatabase(ctx context.Context, url string) (*pgxpool.Pool, error) {
	pool, err := db.Connect(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := db.Check(ctx, pool); err != nil {
		pool.Close()
		return nil, fmt.Errorf("open database: %w", err)
	}
	return pool, nil
}

func reportDrain(cmd *cobra.Command, stage string, result queue.Result, err error) error {
	if err == nil || errors.Is(err, queue.ErrJobsFailed) {
		fmt.Fprintf(cmd.OutOrStdout(), "drain: %s: %d completed, %d failed\n", stage, result.Completed, result.Failed)
	}
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "drain error: %s\n", singleLine(err))
	}
	return err
}

// closeOrAbandon does not wait for a query that River never cancels, such as a fetch behind a lock on river_job, nor
// the 15 seconds that pgx gives a database that stopped answering: the process is about to end, and its connections
// with it.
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
