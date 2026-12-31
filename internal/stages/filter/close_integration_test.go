//go:build integration

package filter_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/JuantoC/LuGen/internal/core/llm"
	"github.com/JuantoC/LuGen/internal/core/queue"
	"github.com/JuantoC/LuGen/internal/stages/filter"
)

const rejectJobCompletion = `CREATE TRIGGER reject_write BEFORE UPDATE ON river_job
FOR EACH ROW WHEN (NEW.state = 'completed') EXECUTE FUNCTION reject_write()`

func TestCA37_AJudgmentIsNotSavedIfItsJobCannotBeCompleted(t *testing.T) {
	for _, tc := range []struct {
		name         string
		usedAttempts int
	}{{"with attempts left", 0}, {"in the last attempt", lastAttemptNext}} {
		t.Run(tc.name, func(t *testing.T) {
			pool := emptyQueue(t)
			answeringClaude(t, goodAnswer().json(t))
			item := seedNote(t, pool, ingestedNote())
			job := insertJob(t, pool, item, tc.usedAttempts)
			rejectWrites(t, pool, rejectJobCompletion)

			got := drain(t)

			got.require(t, queue.Result{Failed: 1})
			got.assertCause(t, rejectedByTheTest)
			assertUntouched(t, pool, item)
			assertJobsPending(t, pool, job)

			acceptWrites(t, pool)
			assertDecidedLater(t, pool, item, job)
		})
	}
}

// workOnce enqueues a job for the item and gives it to the worker in its first attempt, as River does.
func workOnce(t *testing.T, pool *pgxpool.Pool, worker *filter.Worker, itemID int64) error {
	t.Helper()
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		t.Fatalf("create the client that enqueues the job of item %d: %v", itemID, err)
	}
	args := filter.JobArgs{ItemID: itemID}
	inserted, err := client.Insert(withLimit(t, stepLimit), args, nil)
	if err != nil {
		t.Fatalf("enqueue the job of item %d: %v", itemID, err)
	}
	inserted.Job.Attempt = 1
	return worker.Work(withLimit(t, stepLimit), &river.Job[filter.JobArgs]{JobRow: inserted.Job, Args: args})
}

func assertReturnedToTheQueue(t *testing.T, which string, err error) {
	t.Helper()
	snoozed, ok := errors.AsType[*river.JobSnoozeError](err)
	if !ok || snoozed.Duration != 0 {
		t.Errorf("Work() of the %s job error = %v, want river.JobSnooze(0), which does not use up the attempt", which, err)
	}
}

func TestCA38_AWorkerThatGaveUpOnClaudeReturnsTheNextJobWithoutAsking(t *testing.T) {
	pool := emptyQueue(t)
	claude := scriptedClaude(t, unavailable())
	item := seedNote(t, pool, ingestedNote())
	stopped, stop := context.WithCancelCause(t.Context())
	defer stop(nil)
	worker := filter.NewWorker(pool, llm.Client{Timeout: askLimit}, loadedProfiles(), stop)
	for _, which := range []string{"first", "second", "third"} {
		if stopped.Err() != nil {
			t.Fatalf("the drain was stopped before the %s question, want it after the third", which)
		}
		assertReturnedToTheQueue(t, which, workOnce(t, pool, worker, item))
	}
	if cause := context.Cause(stopped); !errors.Is(cause, llm.ErrUnavailable) {
		t.Fatalf("cause that stopped the drain after three questions = %v, want llm.ErrUnavailable", cause)
	}

	next := seedNote(t, pool, ingestedNote().titled("the next note"))
	err := workOnce(t, pool, worker, next)

	assertReturnedToTheQueue(t, "next", err)
	claude.assertRuns(t, 3)
	assertUntouched(t, pool, next)
}

func TestCA39_AnAttemptUsedByAnotherFailureLeavesTwoQuestions(t *testing.T) {
	pool := emptyQueue(t)
	claude := scriptedClaude(t, unstructured())
	item := seedNote(t, pool, ingestedNote())
	insertJob(t, pool, item, 1)

	got := drain(t)

	got.require(t, queue.Result{Failed: 1})
	claude.assertRuns(t, 2)
	assertState(t, pool, item, itemState{Status: "failed", Reason: reasonNoAnswer})
}
