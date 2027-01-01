package filter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/JuantoC/LuGen/internal/core/llm"
	"github.com/JuantoC/LuGen/internal/core/profiles"
	"github.com/JuantoC/LuGen/internal/core/queue"
)

const (
	QueueName   = "filter"
	jobKind     = "filter"
	maxAttempts = 3
	// jobTimeout leaves time to save after the longest question, of 60 seconds, and ends before River rescues the job.
	jobTimeout = 65 * time.Second

	noAnswerRetryWait       = time.Second
	maxUnavailableQuestions = 3

	// unansweredKey is stored in the metadata of the jobs, and must match the JSON tag that readAttempt reads.
	unansweredKey = "unanswered"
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

// Enqueue leaves the commit or rollback of tx to the caller.
func Enqueue(ctx context.Context, tx pgx.Tx, itemIDs []int64) error {
	if len(itemIDs) == 0 {
		return nil
	}
	client, err := river.NewClient(riverpgxv5.New(nil), &river.Config{})
	if err != nil {
		return fmt.Errorf("create the client that enqueues in %s: %w", QueueName, err)
	}
	jobs := make([]river.InsertManyParams, len(itemIDs))
	for i, id := range itemIDs {
		jobs[i].Args = JobArgs{ItemID: id}
	}
	if _, err := client.InsertManyTx(ctx, tx, jobs); err != nil {
		return fmt.Errorf("enqueue %d jobs in %s: %w", len(jobs), QueueName, err)
	}
	return nil
}

// Worker counts the questions in a row without Claude, so each drain needs a new one.
type Worker struct {
	river.WorkerDefaults[JobArgs]
	pool   *pgxpool.Pool
	client llm.Client
	loaded []profiles.Profile
	stop   context.CancelCauseFunc

	unavailableInARow atomic.Int32
}

// NewWorker takes in stop what ends the drain when Claude is unavailable.
func NewWorker(
	pool *pgxpool.Pool, client llm.Client, loaded []profiles.Profile, stop context.CancelCauseFunc,
) *Worker {
	return &Worker{pool: pool, client: client, loaded: loaded, stop: stop}
}

func (w *Worker) Work(ctx context.Context, job *river.Job[JobArgs]) error {
	// River may still start a job that it was already fetching when the drain was stopped.
	if w.unavailableInARow.Load() >= maxUnavailableQuestions {
		return returnToQueue()
	}
	current, err := readAttempt(job)
	if err != nil {
		return err
	}
	return w.process(ctx, current)
}

func (w *Worker) Timeout(*river.Job[JobArgs]) time.Duration {
	return jobTimeout
}

func (w *Worker) process(ctx context.Context, current attempt) error {
	item, err := readItem(ctx, w.pool, current.itemID())
	if errors.Is(err, ErrItemNotFound) {
		return cancelJob(err)
	}
	if err != nil {
		return current.keepJob(ctx, err)
	}
	if item.status != statusIngested {
		return nil
	}
	return w.judgeAndClose(ctx, current)
}

func (w *Worker) judgeAndClose(ctx context.Context, current attempt) error {
	decided, err := judge(ctx, w.pool, w.client, w.loaded, current.itemID())
	if errors.Is(err, llm.ErrUnavailable) {
		return w.waitForClaude(err)
	}
	if err == nil || errors.Is(err, llm.ErrNoAnswer) {
		w.unavailableInARow.Store(0)
	}
	if err != nil {
		return w.closeUnjudged(ctx, current, err)
	}
	return w.saveAndComplete(ctx, current, decided)
}

func (w *Worker) waitForClaude(cause error) error {
	if w.unavailableInARow.Add(1) >= maxUnavailableQuestions {
		w.stop(cause)
	}
	return returnToQueue()
}

func (w *Worker) closeUnjudged(ctx context.Context, current attempt, cause error) error {
	if reason := hopelessReason(cause); reason != "" {
		return w.fail(ctx, current, reason, cause)
	}
	if !errors.Is(cause, llm.ErrNoAnswer) {
		return current.keepJob(ctx, cause)
	}
	if current.isLast() {
		return w.fail(ctx, current, reasonNoAnswer, cause)
	}
	return current.askAgain(ctx)
}

// hopelessReason is empty for an error that another attempt may not have.
func hopelessReason(err error) string {
	switch {
	case errors.Is(err, ErrNoArticle):
		return reasonNoArticle
	case errors.Is(err, ErrUnknownProfile):
		return reasonUnknownProfile
	case errors.Is(err, ErrNoFilter):
		return reasonNoFilter
	}
	return ""
}

// fail cancels the job only once the item is saved as failed: the other order could leave an ingested item without a
// job.
func (w *Worker) fail(ctx context.Context, current attempt, reason string, cause error) error {
	isFailed, err := failIfIngested(ctx, w.pool, current.itemID(), reason)
	if err != nil {
		return current.keepJob(ctx, err)
	}
	if !isFailed {
		return nil
	}
	return cancelJob(cause)
}

func (w *Worker) saveAndComplete(ctx context.Context, current attempt, decided decision) error {
	err := pgx.BeginTxFunc(ctx, w.pool, readCommitted(), func(tx pgx.Tx) error {
		if _, err := saveIfIngested(ctx, tx, current.itemID(), decided); err != nil {
			return err
		}
		if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, current.job); err != nil {
			return fmt.Errorf("complete the job: %w", err)
		}
		return nil
	})
	if err != nil {
		return current.afterFailedSave(ctx, err)
	}
	return nil
}

func returnToQueue() error {
	return fmt.Errorf("return the job to the queue: %w", river.JobSnooze(0))
}

func cancelJob(cause error) error {
	return fmt.Errorf("give up on the job: %w", river.JobCancel(cause))
}

// attempt is one try of a job. The questions that got no structured answer count as used attempts, but River does not
// know them: it discards a job that it rescues in its last attempt, as when the database went down meanwhile.
type attempt struct {
	job        *river.Job[JobArgs]
	unanswered int
}

func readAttempt(job *river.Job[JobArgs]) (attempt, error) {
	var metadata struct {
		Unanswered int `json:"unanswered"`
	}
	if err := json.Unmarshal(job.Metadata, &metadata); err != nil {
		return attempt{}, fmt.Errorf("read the metadata of job %d: %w", job.ID, err)
	}
	return attempt{job: job, unanswered: metadata.Unanswered}, nil
}

func (a attempt) itemID() int64 {
	return a.job.Args.ItemID
}

func (a attempt) isLast() bool {
	return a.job.Attempt+a.unanswered >= a.job.MaxAttempts
}

func (a attempt) askAgain(ctx context.Context) error {
	if err := river.MetadataSet(ctx, unansweredKey, a.unanswered+1); err != nil {
		return fmt.Errorf("count the question without an answer: %w", err)
	}
	return fmt.Errorf("ask again: %w", river.JobSnooze(noAnswerRetryWait))
}

func (a attempt) afterFailedSave(ctx context.Context, cause error) error {
	if errors.Is(cause, errAcceptedMeanwhile) {
		return returnToQueue()
	}
	return a.keepJob(ctx, fmt.Errorf("save the judgment of content item %d: %w", a.itemID(), cause))
}

// keepJob postpones the job in its last attempt, because River would discard it, or ask again in the same drain. River
// itself returns to the queue a job that the end of the drain canceled.
func (a attempt) keepJob(ctx context.Context, cause error) error {
	if !a.isLast() || errors.Is(cause, context.Canceled) {
		return cause
	}
	return fmt.Errorf("keep the job for a later drain: %w", queue.Postpone(ctx, cause))
}
