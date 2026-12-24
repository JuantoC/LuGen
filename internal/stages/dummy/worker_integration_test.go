//go:build integration

package dummy_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/core/queue"
)

const (
	rejectItemCommit = `
CREATE FUNCTION reject_by_test() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	RAISE EXCEPTION 'rejected by the test';
END $$;
CREATE CONSTRAINT TRIGGER reject_by_test AFTER UPDATE ON content_items
	DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_by_test()`
	rejectJobCompletion = `
CREATE FUNCTION reject_by_test() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	RAISE EXCEPTION 'rejected by the test';
END $$;
CREATE TRIGGER reject_by_test BEFORE UPDATE ON river_job
	FOR EACH ROW WHEN (NEW.state = 'completed') EXECUTE FUNCTION reject_by_test()`
	dropRejection = "DROP FUNCTION IF EXISTS reject_by_test CASCADE"
)

// reject installs a trigger that does not outlive the test: the other tests share the tables.
func reject(t *testing.T, pool *pgxpool.Pool, trigger string) {
	t.Helper()
	t.Cleanup(func() {
		if _, err := pool.Exec(context.WithoutCancel(t.Context()), dropRejection); err != nil {
			t.Errorf("drop the trigger of the test: %v", err)
		}
	})
	if _, err := pool.Exec(t.Context(), trigger); err != nil {
		t.Fatalf("create the trigger of the test: %v", err)
	}
}

func TestCA5_RollbackLeavesNeitherTheItemNorTheJobDone(t *testing.T) {
	for _, tc := range []struct{ name, trigger string }{
		{"the commit of the item is rejected", rejectItemCommit},
		{"the completion of the job is rejected", rejectJobCompletion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := emptyQueue(t)
			item := insertIngested(t, pool)
			job := insertJob(t, pool, item, available)
			reject(t, pool, tc.trigger)

			got, err := drain(withLimit(t, drainLimit), t)

			assertDrained(t, got, err, queue.Result{Failed: 1}, queue.ErrJobsFailed)
			assertStatus(t, pool, "after the rollback,", item, "ingested")
			assertJobPending(t, pool, job)
		})
	}
}

func TestCA5_CommitLeavesTheItemAndTheJobDone(t *testing.T) {
	pool := emptyQueue(t)
	item := insertIngested(t, pool)
	job := insertJob(t, pool, item, available)

	got, err := drain(withLimit(t, drainLimit), t)

	assertDrained(t, got, err, queue.Result{Completed: 1}, nil)
	assertStatus(t, pool, "after the commit,", item, "filtered")
	assertJobState(t, pool, job, "completed")
}

func assertDrained(t *testing.T, got queue.Result, err error, want queue.Result, wantErr error) {
	t.Helper()
	if !errors.Is(err, wantErr) {
		t.Fatalf("Drain() = %+v, error %v, want error %v", got, err, wantErr)
	}
	if got != want {
		t.Errorf("Drain() = %+v (error %v), want %+v", got, err, want)
	}
}
