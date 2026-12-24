//go:build integration

package dummy_test

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/JuantoC/LuGen/internal/core/db"
	"github.com/JuantoC/LuGen/internal/core/queue"
	"github.com/JuantoC/LuGen/internal/stages/dummy"
)

const (
	// drainLimit is what a drain may take when it has to wait for River to rescue a job.
	drainLimit        = 30 * time.Second
	missingItem int64 = math.MaxInt64
)

// jobSetup is the row that a job in the queue of dummy has before the drain. Times are relative to now.
type jobSetup struct {
	state       string
	attempt     int
	attemptedIn time.Duration
	scheduledIn time.Duration
}

type jobRow struct {
	State       string
	Attempt     int
	ScheduledAt time.Time
}

type drainOutcome struct {
	result queue.Result
	err    error
}

var available = jobSetup{state: "available"} //nolint:gochecknoglobals // a struct cannot be a constant; no test changes it

// emptyQueue gives the migrated database without the jobs, nor the elected River leader, of any earlier test.
func emptyQueue(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := migratedDatabase(t)
	if _, err := pool.Exec(t.Context(), "TRUNCATE river_job, river_leader"); err != nil {
		t.Fatalf("empty the queue: %v", err)
	}
	return pool
}

func insertJob(t *testing.T, pool *pgxpool.Pool, itemID int64, setup jobSetup) int64 {
	t.Helper()
	const query = `
INSERT INTO river_job (kind, queue, max_attempts, args, state, attempt, attempted_at, scheduled_at)
VALUES ('dummy', 'dummy', 3, jsonb_build_object('item_id', $1::bigint), $2::text::river_job_state, $3::int,
	CASE WHEN $3::int > 0 THEN now() + $4::interval END, now() + $5::interval)
RETURNING id`
	var id int64
	err := pool.QueryRow(
		t.Context(), query, itemID, setup.state, setup.attempt, setup.attemptedIn, setup.scheduledIn,
	).Scan(&id)
	if err != nil {
		t.Fatalf("insert a %s job: %v", setup.state, err)
	}
	return id
}

// insertItemsWithJobs makes the jobs visible all at once, after one of an item that does not exist.
func insertItemsWithJobs(t *testing.T, pool *pgxpool.Pool, count int) []int64 {
	t.Helper()
	const items = "INSERT INTO content_items (status) SELECT 'ingested' FROM generate_series(1, $1::int) RETURNING id"
	const jobs = `
INSERT INTO river_job (kind, queue, max_attempts, args)
SELECT 'dummy', 'dummy', 3, jsonb_build_object('item_id', item)
FROM unnest($1::bigint[]) WITH ORDINALITY AS pending(item, position) ORDER BY position`
	rows, err := pool.Query(t.Context(), items, count)
	if err != nil {
		t.Fatalf("insert %d items: %v", count, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("insert %d items: %v", count, err)
	}
	if _, err := pool.Exec(t.Context(), jobs, slices.Concat([]int64{missingItem}, ids)); err != nil {
		t.Fatalf("insert the jobs of %d items: %v", count, err)
	}
	return ids
}

func readJob(t *testing.T, pool *pgxpool.Pool, id int64) jobRow {
	t.Helper()
	var job jobRow
	const query = "SELECT state::text, attempt, scheduled_at FROM river_job WHERE id = $1"
	err := pool.QueryRow(withLimit(t, stepLimit), query, id).Scan(&job.State, &job.Attempt, &job.ScheduledAt)
	if err != nil {
		t.Fatalf("read job %d: %v", id, err)
	}
	return job
}

func assertJobState(t *testing.T, pool *pgxpool.Pool, id int64, want string) {
	t.Helper()
	if got := readJob(t, pool, id).State; got != want {
		t.Errorf("state of job %d = %q, want %q", id, got, want)
	}
}

func assertJobPending(t *testing.T, pool *pgxpool.Pool, id int64) {
	t.Helper()
	if got := readJob(t, pool, id).State; !slices.Contains([]string{"available", "retryable", "scheduled"}, got) {
		t.Errorf("state of job %d = %q, want it waiting in the queue for a later run", id, got)
	}
}

func countFiltered(t *testing.T, pool *pgxpool.Pool, ids []int64) int {
	t.Helper()
	var filtered int
	const query = "SELECT count(*) FROM content_items WHERE id = ANY($1) AND status = 'filtered'"
	if err := pool.QueryRow(withLimit(t, stepLimit), query, ids).Scan(&filtered); err != nil {
		t.Fatalf("count the filtered items: %v", err)
	}
	return filtered
}

// drain runs on a pool of its own, as each lugen process does.
func drain(ctx context.Context, t *testing.T) (queue.Result, error) {
	t.Helper()
	got := <-startDrain(ctx, t)
	return got.result, got.err
}

// startDrain runs Drain in the background; the test does not end before it does.
func startDrain(ctx context.Context, t *testing.T) <-chan drainOutcome {
	t.Helper()
	pool, err := db.Connect(ctx, testDatabaseURL())
	if err != nil {
		t.Fatalf("Connect(test database) error = %v", err)
	}
	t.Cleanup(pool.Close)
	workers := river.NewWorkers()
	river.AddWorker(workers, dummy.NewWorker(pool))
	outcome := make(chan drainOutcome, 1)
	var running sync.WaitGroup
	running.Go(func() {
		result, err := queue.Drain(ctx, pool, dummy.QueueName, workers, slog.New(slog.DiscardHandler))
		outcome <- drainOutcome{result, err}
	})
	t.Cleanup(running.Wait)
	return outcome
}

// startBlockedDrain returns once a job of the drain is waiting for a lock of holder.
func startBlockedDrain(ctx context.Context, t *testing.T, pool *pgxpool.Pool, holder pgx.Tx) <-chan drainOutcome {
	t.Helper()
	const query = `
SELECT EXISTS (SELECT FROM pg_stat_activity WHERE $1::int4 = ANY(pg_blocking_pids(pid))) FROM pg_sleep(0.02)`
	pid := holder.Conn().PgConn().PID()
	limit, cancel := context.WithTimeout(ctx, stepLimit)
	defer cancel()
	outcome := startDrain(ctx, t)
	for blocked := false; !blocked; {
		if err := pool.QueryRow(limit, query, pid).Scan(&blocked); err != nil {
			t.Fatalf("wait until a job of Drain() is blocked: %v", err)
		}
		if len(outcome) > 0 {
			got := <-outcome
			t.Fatalf("Drain() = %+v, %v while its job was locked, want it to wait", got.result, got.err)
		}
	}
	return outcome
}

func TestCA1_DrainDoesNotCountAJobDiscardedInAnEarlierRun(t *testing.T) {
	pool := emptyQueue(t)
	exhausted := jobSetup{state: "running", attempt: 3, attemptedIn: -3 * time.Hour, scheduledIn: -3 * time.Hour}
	old := insertJob(t, pool, insertIngested(t, pool), exhausted)
	// What the rescue of an earlier drain leaves of a job whose process died.
	const discard = `
UPDATE river_job SET state = 'discarded', finalized_at = now() - interval '1 hour', attempted_by = '{dead-process}',
	errors = ARRAY[jsonb_build_object('at', now() - interval '1 hour', 'attempt', 3, 'error', 'rescued', 'trace', '')]
WHERE id = $1`
	if _, err := pool.Exec(t.Context(), discard, old); err != nil {
		t.Fatalf("discard job %d: %v", old, err)
	}
	item := insertIngested(t, pool)
	job := insertJob(t, pool, item, available)

	got, err := drain(withLimit(t, drainLimit), t)

	assertDrained(t, got, err, queue.Result{Completed: 1}, nil)
	assertStatus(t, pool, "after the drain,", item, "filtered")
	assertJobState(t, pool, job, "completed")
	assertJobState(t, pool, old, "discarded")
}

func TestCA6_DrainProcessesJobsWhoseTimeHasCome(t *testing.T) {
	for _, setup := range []jobSetup{
		{state: "retryable", attempt: 1, attemptedIn: -2 * time.Minute, scheduledIn: -time.Minute},
		{state: "scheduled", scheduledIn: -time.Minute},
	} {
		t.Run(setup.state, func(t *testing.T) {
			pool := emptyQueue(t)
			item := insertIngested(t, pool)
			job := insertJob(t, pool, item, setup)

			got, err := drain(withLimit(t, drainLimit), t)

			assertDrained(t, got, err, queue.Result{Completed: 1}, nil)
			assertStatus(t, pool, "after the drain,", item, "filtered")
			assertJobState(t, pool, job, "completed")
		})
	}
}

func TestCA7_DrainLeavesJobsOfAFarFutureAlone(t *testing.T) {
	for _, setup := range []jobSetup{
		{state: "retryable", attempt: 1, attemptedIn: -time.Minute, scheduledIn: time.Hour},
		{state: "scheduled", scheduledIn: time.Hour},
	} {
		t.Run(setup.state, func(t *testing.T) {
			pool := emptyQueue(t)
			item := insertIngested(t, pool)
			job := insertJob(t, pool, item, setup)
			before := readJob(t, pool, job)

			got, err := drain(withLimit(t, drainLimit), t)

			assertDrained(t, got, err, queue.Result{}, nil)
			assertStatus(t, pool, "after the drain,", item, "ingested")
			if diff := cmp.Diff(before, readJob(t, pool, job)); diff != "" {
				t.Errorf("job after the drain (-before +after):\n%s", diff)
			}
		})
	}
}

func TestCA8_DrainWaitsForItsOwnJobLongerThanTheStopTakes(t *testing.T) {
	// More than the 5 seconds that stopping the client gives to a running job: only a drain that counts its own job
	// as pending is still there.
	const held = 8 * time.Second
	pool := emptyQueue(t)
	item := insertIngested(t, pool)
	job := insertJob(t, pool, item, available)
	holder := begin(t, pool)
	execSQL(t, holder, "SELECT id FROM content_items WHERE id = $1 FOR UPDATE", item)

	outcome := startBlockedDrain(withLimit(t, drainLimit), t, pool, holder)
	select {
	case got := <-outcome:
		t.Fatalf("Drain() = %+v, %v while its job was locked, want it to wait", got.result, got.err)
	case <-time.After(held):
	}
	rollback(t, holder)

	got := <-outcome
	assertDrained(t, got.result, got.err, queue.Result{Completed: 1}, nil)
	assertStatus(t, pool, "after the drain,", item, "filtered")
	assertJobState(t, pool, job, "completed")
}

func TestCA10_DrainGivesUpOnABlockedJobAtTheDeadline(t *testing.T) {
	const (
		// Enough to start the client and take the job: startBlockedDrain fails the test if it is not.
		patience  = 5 * time.Second
		stopLimit = 10 * time.Second
	)
	pool := emptyQueue(t)
	item := insertIngested(t, pool)
	// A job that already failed must not turn the deadline into ErrJobsFailed.
	insertJob(t, pool, missingItem, available)
	job := insertJob(t, pool, item, available)
	holder := begin(t, pool)
	execSQL(t, holder, "SELECT id FROM content_items WHERE id = $1 FOR UPDATE", item)

	giveUpAt := time.Now().Add(patience + stopLimit)
	outcome := startBlockedDrain(withLimit(t, patience), t, pool, holder)

	err := waitForDrain(t, outcome, holder, time.Until(giveUpAt))
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, queue.ErrJobsFailed) {
		t.Errorf("Drain() past its deadline error = %v, want context.DeadlineExceeded and not ErrJobsFailed", err)
	}
	rollback(t, holder)
	assertStatus(t, pool, "after the deadline,", item, "ingested")
	if got := readJob(t, pool, job).State; slices.Contains([]string{"completed", "cancelled", "discarded"}, got) {
		t.Errorf("state of the blocked job = %q, want it not finished", got)
	}
}

// waitForDrain gives the error of a drain that has to end while holder still has its lock.
func waitForDrain(t *testing.T, outcome <-chan drainOutcome, holder pgx.Tx, limit time.Duration) error {
	t.Helper()
	select {
	case got := <-outcome:
		return got.err
	case <-time.After(limit):
		// Releases the lock, so that Drain ends and the test can too.
		rollback(t, holder)
		t.Fatalf("Drain() did not return in %v with its job locked", limit)
		return nil
	}
}

func TestCA11_DrainProcessesTwoHundredJobs(t *testing.T) {
	const valid = 199
	pool := emptyQueue(t)
	items := insertItemsWithJobs(t, pool, valid)

	got, err := drain(withLimit(t, time.Minute), t)

	assertDrained(t, got, err, queue.Result{Completed: valid, Failed: 1}, queue.ErrJobsFailed)
	if filtered := countFiltered(t, pool, items); filtered != valid {
		t.Errorf("filtered items = %d, want %d", filtered, valid)
	}
}

func TestCA17_DrainCountsAJobWithUnreadableArgumentsAsFailed(t *testing.T) {
	pool := emptyQueue(t)
	item := insertIngested(t, pool)
	unreadable := insertJob(t, pool, item, available)
	const spoil = `UPDATE river_job SET args = '{"item_id": "not a number"}' WHERE id = $1`
	if _, err := pool.Exec(t.Context(), spoil, unreadable); err != nil {
		t.Fatalf("spoil the arguments of job %d: %v", unreadable, err)
	}
	valid := insertJob(t, pool, item, available)

	got, err := drain(withLimit(t, drainLimit), t)

	assertDrained(t, got, err, queue.Result{Completed: 1, Failed: 1}, queue.ErrJobsFailed)
	assertStatus(t, pool, "after the drain,", item, "filtered")
	assertJobState(t, pool, valid, "completed")
	if state := readJob(t, pool, unreadable).State; state == "completed" {
		t.Errorf("state of the job with unreadable arguments = %q, want it not completed", state)
	}
}

func TestCA20_DrainWaitsForTheRescueOfAnOrphanJob(t *testing.T) {
	for name, age := range map[string]time.Duration{
		"started two hours ago": 2 * time.Hour,
		// Less than the hour that River waits by default before it rescues a job.
		"started ten minutes ago": 10 * time.Minute,
	} {
		t.Run(name, func(t *testing.T) {
			pool := emptyQueue(t)
			item := insertIngested(t, pool)
			job := insertJob(t, pool, item, jobSetup{state: "running", attempt: 1, attemptedIn: -age, scheduledIn: -age})

			got, err := drain(withLimit(t, drainLimit), t)

			assertDrained(t, got, err, queue.Result{Completed: 1}, nil)
			assertStatus(t, pool, "after the drain,", item, "filtered")
			assertJobState(t, pool, job, "completed")
		})
	}
}

func TestCA21_DrainReportsAnOrphanJobDiscardedByTheRescue(t *testing.T) {
	pool := emptyQueue(t)
	item := insertIngested(t, pool)
	exhausted := jobSetup{state: "running", attempt: 3, attemptedIn: -2 * time.Hour, scheduledIn: -2 * time.Hour}
	job := insertJob(t, pool, item, exhausted)

	got, err := drain(withLimit(t, drainLimit), t)

	assertDrained(t, got, err, queue.Result{Failed: 1}, queue.ErrJobsFailed)
	assertStatus(t, pool, "after the drain,", item, "ingested")
	assertJobState(t, pool, job, "discarded")
}

func TestCA23_TwoDrainsAtOnceCountEachJobOnce(t *testing.T) {
	const enqueuedMeanwhile = 50
	pool := emptyQueue(t)
	locked := insertIngested(t, pool)
	insertJob(t, pool, locked, available)
	holder := begin(t, pool)
	execSQL(t, holder, "SELECT id FROM content_items WHERE id = $1 FOR UPDATE", locked)

	first := startBlockedDrain(withLimit(t, time.Minute), t, pool, holder)
	items := append(insertItemsWithJobs(t, pool, enqueuedMeanwhile), locked)
	// The second one ends while the first still holds its job, so both overlap with everything it finishes.
	b := <-startDrain(withLimit(t, drainLimit), t)
	rollback(t, holder)
	a := <-first

	total := queue.Result{Completed: a.result.Completed + b.result.Completed, Failed: a.result.Failed + b.result.Failed}
	want := queue.Result{Completed: countFiltered(t, pool, items), Failed: 1}
	if total != want || want.Completed != len(items) {
		t.Errorf("Drain() twice at once = %+v and %+v, want %d completed and 1 failed in all", a.result, b.result, len(items))
	}
	assertOnlyOneFailed(t, a.err, b.err)
}

func TestCA23_TwoDrainsAtOnceCountAJobDiscardedByTheRescueOnce(t *testing.T) {
	pool := emptyQueue(t)
	item := insertIngested(t, pool)
	exhausted := jobSetup{state: "running", attempt: 3, attemptedIn: -2 * time.Hour, scheduledIn: -2 * time.Hour}
	job := insertJob(t, pool, item, exhausted)
	const orphan = "UPDATE river_job SET attempted_by = '{dead-process}' WHERE id = $1"
	if _, err := pool.Exec(t.Context(), orphan, job); err != nil {
		t.Fatalf("give job %d to a dead process: %v", job, err)
	}

	ctx := withLimit(t, drainLimit)
	first, second := startDrain(ctx, t), startDrain(ctx, t)
	a, b := <-first, <-second

	if a.result.Completed+b.result.Completed != 0 || a.result.Failed+b.result.Failed != 1 {
		t.Errorf("Drain() twice at once = %+v and %+v, want 0 completed and 1 failed in all", a.result, b.result)
	}
	assertOnlyOneFailed(t, a.err, b.err)
	assertStatus(t, pool, "after both drains,", item, "ingested")
	assertJobState(t, pool, job, "discarded")
}

func assertOnlyOneFailed(t *testing.T, first, second error) {
	t.Helper()
	if errors.Is(first, queue.ErrJobsFailed) == errors.Is(second, queue.ErrJobsFailed) {
		t.Errorf("Drain() errors = %v and %v, want ErrJobsFailed in exactly one", first, second)
	}
	if first != nil && second != nil {
		t.Errorf("Drain() errors = %v and %v, want nil in the one without failed jobs", first, second)
	}
}
