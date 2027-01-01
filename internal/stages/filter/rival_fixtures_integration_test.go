//go:build integration

package filter_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/core/llm"
)

const (
	// otherProcess is the application_name of the sessions of another lugen that accepts a note at the same time.
	otherProcess = "other-lugen"

	acceptedMeanwhile = "another note of the profile was accepted meanwhile, run it again"
)

// gated is the same reply, given only when the test opens the run that gives it.
func (r reply) gated() reply {
	const gate = `: > "$rec/asked$n"
while [ ! -e "$rec/open$n" ]; do sleep 0.01; done`
	r.steps = append([]string{gate}, r.steps...)
	return r
}

func (f fakeClaude) open(t *testing.T, run int) {
	t.Helper()
	f.write(t, fmt.Sprintf("open%d", run), "")
}

// waitRun waits until the n-th run of claude has its question; it fails if what asks ends before that.
func waitRun[T any](t *testing.T, f fakeClaude, n int, done <-chan T) {
	t.Helper()
	waitRecord(t, f, fmt.Sprintf("asked%d", n), done)
}

func repeatedAnswer() answer {
	return answer{Kind: "discovery", Score: 5, Repeats: true, Reason: "Ya se contó."}
}

// acceptElsewhere stores a note that another process has just accepted.
func acceptElsewhere(t *testing.T, pool *pgxpool.Pool, n note) int64 {
	t.Helper()
	item := seedNote(t, pool, n.in("filtered"))
	seedJudgment(t, pool, item, judgedAgo(0, 5))
	return item
}

// holdKey is a lock of one key that only the tests use.
const holdKey = 20270101

// The trigger is deferred: the process that changes the item has written everything and is committing.
const createHold = `
CREATE FUNCTION hold_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	PERFORM pg_advisory_xact_lock(%d);
	RETURN NULL;
END $$;
CREATE CONSTRAINT TRIGGER hold_commit AFTER UPDATE ON content_items
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.id = %d) EXECUTE FUNCTION hold_commit()`

// holdCommit keeps open the transaction that changes the item until the test calls release.
func holdCommit(t *testing.T, pool *pgxpool.Pool, itemID int64) (release func()) {
	t.Helper()
	execSQL(t, pool, fmt.Sprintf(createHold, holdKey, itemID))
	t.Cleanup(func() {
		if _, err := pool.Exec(context.WithoutCancel(t.Context()), "DROP FUNCTION hold_commit CASCADE"); err != nil {
			t.Errorf("stop holding commits: %v", err)
		}
	})
	return takeHoldKey(t, pool)
}

func takeHoldKey(t *testing.T, pool *pgxpool.Pool) (release func()) {
	t.Helper()
	ctx := context.WithoutCancel(t.Context())
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the commit: %v", err)
	}
	// After release it is already closed.
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1::bigint)", holdKey); err != nil {
		t.Fatalf("hold the commit: %v", err)
	}
	return func() {
		t.Helper()
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("release the commit: %v", err)
		}
	}
}

// waitBlockedAs waits until a session with that application_name waits for a lock; it fails if its process ends before.
func waitBlockedAs[T any](t *testing.T, pool *pgxpool.Pool, name string, done <-chan T) {
	t.Helper()
	const query = `
SELECT EXISTS (SELECT FROM pg_stat_activity WHERE application_name = $1 AND wait_event_type = 'Lock')
FROM pg_sleep(0.02)`
	ctx := withLimit(t, stepLimit)
	for blocked := false; !blocked; {
		select {
		case got := <-done:
			t.Fatalf("%s ended with %v, want it to wait for the lock that the other process holds", name, got)
		default:
		}
		if err := pool.QueryRow(ctx, query, name).Scan(&blocked); err != nil {
			t.Fatalf("wait for %s to be blocked: %v", name, err)
		}
	}
}

// saveElsewhere starts another process that accepts the note with the next run of claude, and returns when it only has
// to commit. finish lets it, and checks that it did.
func saveElsewhere(t *testing.T, pool *pgxpool.Pool, n note) (finish func()) {
	t.Helper()
	item := seedNote(t, pool, n)
	release := holdCommit(t, pool, item)
	done := start(t, connect(t, map[string]string{"application_name": otherProcess}), item)
	waitBlockedAs(t, pool, otherProcess, done)
	return func() {
		t.Helper()
		release()
		waitOutcome(t, done).require(t, "filtered")
	}
}

// caller is one of the two commands that filter a note. What it starts gives its error.
type caller struct {
	name  string
	start func(t *testing.T, pool *pgxpool.Pool, itemID int64) <-chan error
}

func callers() []caller {
	return []caller{
		{"run", func(t *testing.T, pool *pgxpool.Pool, itemID int64) <-chan error {
			t.Helper()
			return errorsOf(start(t, pool, itemID), func(o outcome) error { return o.err })
		}},
		{"drain", func(t *testing.T, pool *pgxpool.Pool, itemID int64) <-chan error {
			t.Helper()
			insertJob(t, pool, itemID, 0)
			done := startDrain(t.Context(), t, pool, llm.Client{Timeout: askLimit})
			return errorsOf(done, func(d drained) error { return d.err })
		}},
	}
}

func errorsOf[T any](done <-chan T, errorOf func(T) error) <-chan error {
	failed := make(chan error, 1)
	go func() { failed <- errorOf(<-done) }()
	return failed
}

// waitEnded waits for a caller that has to end well.
func waitEnded(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ended with error %v, want nil", err)
		}
	case <-time.After(stepLimit):
		t.Fatalf("did not end within %v, want it not to wait for the other process", stepLimit)
	}
}

// requireAcceptedMeanwhile is the end of a run whose judgment another process left out of date.
func (o outcome) requireAcceptedMeanwhile(t *testing.T) {
	t.Helper()
	o.requireErrorText(t, acceptedMeanwhile)
}
