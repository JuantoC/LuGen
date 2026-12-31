package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/riverqueue/river"
	"github.com/spf13/cobra"

	"github.com/JuantoC/LuGen/internal/core/llm"
	"github.com/JuantoC/LuGen/internal/core/profiles"
	"github.com/JuantoC/LuGen/internal/core/queue"
	"github.com/JuantoC/LuGen/internal/stages/dummy"
	"github.com/JuantoC/LuGen/internal/stages/filter"
)

const drainTimeout = 5 * time.Minute

func newDrainCmd(deps Deps) *cobra.Command {
	return &cobra.Command{
		Use:       "drain <stage>",
		Short:     "Process every pending job of a stage and exit",
		ValidArgs: []string{stageDummy, stageFilter},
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
	loaded, err := d.loadProfiles(cmd)
	if err != nil {
		return err
	}
	result, err := drainStage(cmd.Context(), d.Config.DatabaseURL, loaded, args[0])
	return reportDrain(cmd, args[0], result, err)
}

func drainStage(ctx context.Context, url string, loaded []profiles.Profile, stage string) (queue.Result, error) {
	pool, err := openDatabase(ctx, url)
	if err != nil {
		return queue.Result{}, err
	}
	defer closeOrAbandon(pool)
	ctx, cancel := context.WithTimeout(ctx, drainTimeout)
	defer cancel()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	// River rescues stuck jobs of every queue and discards those of an unregistered kind: every stage goes here.
	workers := river.NewWorkers()
	river.AddWorker(workers, dummy.NewWorker(pool))
	river.AddWorker(workers, filter.NewWorker(pool, llm.Client{}, loaded, stop))
	// River only logs that it cannot fetch jobs or elect a leader, and stderr has room for a single line.
	var riverError lastRecord
	logger := slog.New(slog.NewTextHandler(&riverError, &slog.HandlerOptions{Level: slog.LevelError}))
	drain, queueName := queue.Drain, dummy.QueueName
	if stage == stageFilter {
		// Two notes of the same story judged at once would not see each other.
		drain, queueName = queue.DrainOneByOne, filter.QueueName
	}
	result, err := drain(ctx, pool, queueName, workers, logger)
	return result, riverError.explain(err)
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

func reportDrain(cmd *cobra.Command, stage string, result queue.Result, err error) error {
	if err == nil || errors.Is(err, queue.ErrJobsFailed) {
		fmt.Fprintf(cmd.OutOrStdout(), "drain: %s: %d completed, %d failed\n", stage, result.Completed, result.Failed)
	}
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "drain error: %s\n", singleLine(err))
	}
	return err
}
