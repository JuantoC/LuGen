// Package queue drains the jobs of a River queue on demand.
package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

const (
	maxWorkers   = 10
	pollInterval = 100 * time.Millisecond
	// rescueStuckJobsAfter has to stay above the Timeout of every worker, or River rescues jobs that still run.
	rescueStuckJobsAfter = 70 * time.Second
	// dueSoon covers the first retry of River, about 1 second away, and not the second one, about 16.
	dueSoon         = 5 * time.Second
	softStopTimeout = 5 * time.Second
	// stopTimeout leaves time to record the canceled jobs, within the 10 seconds that docker stop waits.
	stopTimeout = softStopTimeout + 2*time.Second
	// postponement outlasts the longest drain, of 5 minutes, so that a postponed job does not come back in the same one.
	postponement = 10 * time.Minute
)

var ErrJobsFailed = errors.New("jobs failed")

// Result counts distinct jobs, not attempts.
type Result struct {
	Completed int
	Failed    int
}

type drainRun struct {
	pool       *pgxpool.Pool
	queueName  string
	maxWorkers int
	clientID   string
	startedAt  time.Time
}

// Drain returns a valid Result also with ErrJobsFailed. If ctx is canceled, the error is its cause. The caller owns
// pool: after an interrupted drain, River may still hold a connection whose query it does not cancel.
func Drain(
	ctx context.Context, pool *pgxpool.Pool, queueName string, workers *river.Workers, logger *slog.Logger,
) (Result, error) {
	run := drainRun{pool: pool, queueName: queueName, maxWorkers: maxWorkers}
	return run.drain(ctx, workers, logger)
}

// DrainOneByOne is Drain without two jobs at once.
func DrainOneByOne(
	ctx context.Context, pool *pgxpool.Pool, queueName string, workers *river.Workers, logger *slog.Logger,
) (Result, error) {
	run := drainRun{pool: pool, queueName: queueName, maxWorkers: 1}
	return run.drain(ctx, workers, logger)
}

// Postpone is what a worker returns to keep its job, without using up the attempt, for a later drain. The current one
// counts it as failed with that cause.
func Postpone(ctx context.Context, cause error) error {
	// A snoozed job records no error, so countJobs reads the cause from its output.
	return errors.Join(river.RecordOutput(ctx, cause.Error()), river.JobSnooze(postponement))
}

func (r drainRun) drain(ctx context.Context, workers *river.Workers, logger *slog.Logger) (Result, error) {
	client, err := r.newClient(workers, logger)
	if err != nil {
		return Result{}, err
	}
	r.clientID, r.startedAt = client.ID(), time.Now()
	pending, err := r.hasPendingJobs(ctx)
	if err != nil || !pending {
		return Result{}, err
	}
	if err := r.workPendingJobs(ctx, client); err != nil {
		return Result{}, err
	}
	return r.countJobs(ctx)
}

func (r drainRun) newClient(workers *river.Workers, logger *slog.Logger) (*river.Client[pgx.Tx], error) {
	client, err := river.NewClient(riverpgxv5.New(r.pool), &river.Config{
		FetchPollInterval: pollInterval,
		Logger:            logger,
		// LISTEN would open one more connection, outside the limit of the pool.
		PollOnly:             true,
		Queues:               map[string]river.QueueConfig{r.queueName: {MaxWorkers: r.maxWorkers}},
		RescueStuckJobsAfter: rescueStuckJobsAfter,
		SoftStopTimeout:      softStopTimeout,
		Workers:              workers,
	})
	if err != nil {
		return nil, fmt.Errorf("create client of queue %s: %w", r.queueName, err)
	}
	return client, nil
}

// failure leaves out err if ctx is canceled: it is only the consequence.
func (r drainRun) failure(ctx context.Context, step string, err error) error {
	if cause := context.Cause(ctx); cause != nil {
		return fmt.Errorf("drain of queue %s interrupted: %w", r.queueName, cause)
	}
	return fmt.Errorf("%s queue %s: %w", step, r.queueName, err)
}

func (r drainRun) workPendingJobs(ctx context.Context, client *river.Client[pgx.Tx]) error {
	if err := client.Start(ctx); err != nil {
		return r.failure(ctx, "start client of", err)
	}
	return errors.Join(r.waitUntilNonePending(ctx), stop(ctx, client))
}

func (r drainRun) waitUntilNonePending(ctx context.Context) error {
	pending, err := r.hasPendingJobs(ctx)
	for pending && err == nil {
		time.Sleep(pollInterval)
		pending, err = r.hasPendingJobs(ctx)
	}
	return err
}

func stop(ctx context.Context, client *river.Client[pgx.Tx]) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	if err := client.Stop(ctx); err != nil {
		return fmt.Errorf("stop queue client: %w", err)
	}
	return nil
}

// hasPendingJobs leaves out the jobs that another live process runs and those of a far future.
func (r drainRun) hasPendingJobs(ctx context.Context) (bool, error) {
	const query = `
SELECT EXISTS (
	SELECT FROM river_job
	WHERE queue = $1 AND (
		state = 'available'
		OR (state IN ('retryable', 'scheduled') AND scheduled_at <= now() + $2::interval)
		OR (state = 'running' AND (
			attempted_at < now() - $3::interval OR attempted_by[cardinality(attempted_by)] = $4
		))
	)
)`
	var pending bool
	err := r.pool.QueryRow(ctx, query, r.queueName, dueSoon, rescueStuckJobsAfter, r.clientID).Scan(&pending)
	if err != nil {
		return false, r.failure(ctx, "look for pending jobs in", err)
	}
	return pending, nil
}

// countJobs gives each job to the last client that tried it. A job that the rescue discarded was last tried by a
// dead process, and shows as finished long after its attempt began: the first drain that marks it counts it.
func (r drainRun) countJobs(ctx context.Context) (Result, error) {
	const query = `
WITH rescued AS (
	UPDATE river_job SET metadata = metadata || jsonb_build_object('drain_counted_by', $2::text)
	WHERE queue = $1 AND state IN ('cancelled', 'discarded')
		AND finalized_at >= $3 AND attempted_at < finalized_at - $4::interval
		AND attempted_by[cardinality(attempted_by)] IS DISTINCT FROM $2
		AND NOT metadata ? 'drain_counted_by'
	RETURNING state, errors, metadata
), counted AS (
	SELECT state, errors, metadata FROM river_job WHERE queue = $1 AND attempted_by[cardinality(attempted_by)] = $2
	UNION ALL
	SELECT state, errors, metadata FROM rescued
)
SELECT
	count(*) FILTER (WHERE state = 'completed'),
	count(*) FILTER (WHERE state <> 'completed'),
	coalesce(min(
		CASE state WHEN 'scheduled' THEN metadata->>'output' ELSE errors[cardinality(errors)]->>'error' END
	) FILTER (WHERE state <> 'completed'), 'unknown cause')
FROM counted`
	var result Result
	var cause string
	err := r.pool.QueryRow(ctx, query, r.queueName, r.clientID, r.startedAt, rescueStuckJobsAfter).
		Scan(&result.Completed, &result.Failed, &cause)
	if err != nil {
		return Result{}, r.failure(ctx, "count the jobs of", err)
	}
	if result.Failed > 0 {
		return result, fmt.Errorf("%d %w: %s", result.Failed, ErrJobsFailed, cause)
	}
	return result, nil
}
