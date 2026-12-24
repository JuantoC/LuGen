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
)

var ErrJobsFailed = errors.New("jobs failed")

// Result counts distinct jobs, not attempts.
type Result struct {
	Completed int
	Failed    int
}

type drainRun struct {
	pool      *pgxpool.Pool
	queueName string
	clientID  string
	startedAt time.Time
}

// Drain returns a valid Result also with ErrJobsFailed. The caller owns pool: after an interrupted drain, River may
// still hold a connection whose query it does not cancel.
func Drain(
	ctx context.Context, pool *pgxpool.Pool, queueName string, workers *river.Workers, logger *slog.Logger,
) (Result, error) {
	client, err := newClient(pool, queueName, workers, logger)
	if err != nil {
		return Result{}, err
	}
	run := drainRun{pool: pool, queueName: queueName, clientID: client.ID(), startedAt: time.Now()}
	pending, err := run.hasPendingJobs(ctx)
	if err != nil || !pending {
		return Result{}, err
	}
	if err := run.workPendingJobs(ctx, client); err != nil {
		return Result{}, err
	}
	return run.countJobs(ctx)
}

func newClient(
	pool *pgxpool.Pool, queueName string, workers *river.Workers, logger *slog.Logger,
) (*river.Client[pgx.Tx], error) {
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		FetchPollInterval: pollInterval,
		Logger:            logger,
		// LISTEN would open one more connection, outside the limit of the pool.
		PollOnly:             true,
		Queues:               map[string]river.QueueConfig{queueName: {MaxWorkers: maxWorkers}},
		RescueStuckJobsAfter: rescueStuckJobsAfter,
		SoftStopTimeout:      softStopTimeout,
		Workers:              workers,
	})
	if err != nil {
		return nil, fmt.Errorf("create client of queue %s: %w", queueName, err)
	}
	return client, nil
}

func (r drainRun) workPendingJobs(ctx context.Context, client *river.Client[pgx.Tx]) error {
	if err := client.Start(ctx); err != nil {
		return fmt.Errorf("start client of queue %s: %w", r.queueName, err)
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
		return false, fmt.Errorf("look for pending jobs in queue %s: %w", r.queueName, err)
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
	RETURNING state, errors
), counted AS (
	SELECT state, errors FROM river_job WHERE queue = $1 AND attempted_by[cardinality(attempted_by)] = $2
	UNION ALL
	SELECT state, errors FROM rescued
)
SELECT
	count(*) FILTER (WHERE state = 'completed'),
	count(*) FILTER (WHERE state <> 'completed'),
	coalesce(min(errors[cardinality(errors)]->>'error') FILTER (WHERE state <> 'completed'), 'unknown cause')
FROM counted`
	var result Result
	var cause string
	err := r.pool.QueryRow(ctx, query, r.queueName, r.clientID, r.startedAt, rescueStuckJobsAfter).
		Scan(&result.Completed, &result.Failed, &cause)
	if err != nil {
		return Result{}, fmt.Errorf("count the jobs of queue %s: %w", r.queueName, err)
	}
	if result.Failed > 0 {
		return result, fmt.Errorf("%d %w: %s", result.Failed, ErrJobsFailed, cause)
	}
	return result, nil
}
