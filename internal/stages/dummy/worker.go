package dummy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

const (
	QueueName   = "dummy"
	jobKind     = "dummy"
	maxAttempts = 3
	jobTimeout  = time.Minute
)

type JobArgs struct {
	ItemID int64 `json:"item_id"`
}

func (JobArgs) Kind() string {
	return jobKind
}

func (JobArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueueName, MaxAttempts: maxAttempts}
}

type Worker struct {
	river.WorkerDefaults[JobArgs]
	pool *pgxpool.Pool
}

func NewWorker(pool *pgxpool.Pool) *Worker {
	return &Worker{pool: pool}
}

func (w *Worker) Work(ctx context.Context, job *river.Job[JobArgs]) error {
	err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		return processAndComplete(ctx, tx, job)
	})
	if errors.Is(err, ErrItemNotFound) || errors.Is(err, ErrStatusNotProcessed) {
		err = river.JobCancel(err)
	}
	if err != nil {
		return fmt.Errorf("work dummy job %d: %w", job.ID, err)
	}
	return nil
}

func (w *Worker) Timeout(*river.Job[JobArgs]) time.Duration {
	return jobTimeout
}

func processAndComplete(ctx context.Context, tx pgx.Tx, job *river.Job[JobArgs]) error {
	if _, err := Process(ctx, tx, job.Args.ItemID); err != nil {
		return err
	}
	if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
		return fmt.Errorf("complete the job: %w", err)
	}
	return nil
}
