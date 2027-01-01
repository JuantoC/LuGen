//go:build integration

package queue_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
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
)

const (
	defaultTestDatabaseURL = "postgresql://lugen:lugen@localhost:5432/lugen_test"

	testQueue = "queue_test"

	// stepLimit bounds every wait of these tests: a step that never happens fails the test instead of hanging it.
	stepLimit = 10 * time.Second
	// drainLimit is what a drain may take when it has to wait for River to rescue a job.
	drainLimit = 30 * time.Second
)

// emptyJobs protects whatever LUGEN_TEST_DATABASE_URL points at: these tests delete every job. An elected leader of an
// earlier test would delay the rescues.
const emptyJobs = `
DO $$ BEGIN
	IF current_database() NOT LIKE 'lugen\_test%' THEN
		RAISE EXCEPTION 'refusing to run on %: its name does not start with lugen_test', current_database();
	END IF;
	TRUNCATE river_job, river_leader;
END $$`

var errBroken = errors.New("broken by the test")

// jobArgs asks the worker to wait for the advisory lock of Key, and then to fail for good if Broken.
type jobArgs struct {
	Key    int64 `json:"key"`
	Broken bool  `json:"broken"`
}

func (jobArgs) Kind() string { return "queue_test" }

// recorder counts the times that each key was worked, by any worker of the test.
type recorder struct {
	mu   sync.Mutex
	runs map[int64]int
}

func newRecorder() *recorder {
	return &recorder{runs: map[int64]int{}}
}

func (r *recorder) add(key int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs[key]++
}

func (r *recorder) assertRuns(t *testing.T, want map[int64]int) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if diff := cmp.Diff(want, r.runs); diff != "" {
		t.Errorf("times that the job of each key ran mismatch (-want +got):\n%s", diff)
	}
}

type lockWorker struct {
	river.WorkerDefaults[jobArgs]
	pool *pgxpool.Pool
	seen *recorder
}

func (w *lockWorker) Work(ctx context.Context, job *river.Job[jobArgs]) error {
	w.seen.add(job.Args.Key)
	if _, err := w.pool.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", job.Args.Key); err != nil {
		return err
	}
	if job.Args.Broken {
		return river.JobCancel(errBroken)
	}
	return nil
}

// Timeout is under the 70 seconds after which a drain takes a running job for one of a dead process.
func (*lockWorker) Timeout(*river.Job[jobArgs]) time.Duration { return time.Minute }

func testDatabaseURL() string {
	if u := os.Getenv("LUGEN_TEST_DATABASE_URL"); u != "" {
		return u
	}
	return defaultTestDatabaseURL
}

func withLimit(t *testing.T, limit time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	t.Cleanup(cancel)
	return ctx
}

func connect(ctx context.Context, t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := db.Connect(ctx, testDatabaseURL())
	if err != nil {
		t.Fatalf("Connect(test database) error = %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// emptyQueue gives the migrated database without the jobs of any earlier test.
func emptyQueue(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := connect(t.Context(), t)
	if err := db.Check(t.Context(), pool); err != nil {
		t.Fatalf("Check(test database) error = %v, want nil: is lugen_test up?", err)
	}
	if err := db.Migrate(t.Context(), pool, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("Migrate(test database) error = %v", err)
	}
	execSQL(t, pool, emptyJobs)
	return pool
}

func execSQL(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(withLimit(t, stepLimit), sql, args...); err != nil {
		t.Fatalf("exec %q error = %v", sql, err)
	}
}

// jobSetup is the row that a job has before the drain. Times are relative to now.
type jobSetup struct {
	state       string
	attempt     int
	attemptedIn time.Duration
	scheduledIn time.Duration
}

// orphan is a job that a process which died was running since then.
func orphan(attempt int, age time.Duration) jobSetup {
	return jobSetup{state: "running", attempt: attempt, attemptedIn: -age, scheduledIn: -age}
}

func insertJob(t *testing.T, pool *pgxpool.Pool, args jobArgs, setup jobSetup) int64 {
	t.Helper()
	const query = `
INSERT INTO river_job (kind, queue, max_attempts, args, state, attempt, attempted_at, attempted_by, scheduled_at)
VALUES ($1, $2, 3, $3, $4::text::river_job_state, $5::int,
	CASE WHEN $5::int > 0 THEN now() + $6::interval END, CASE WHEN $5::int > 0 THEN '{dead-process}'::text[] END,
	now() + $7::interval)
RETURNING id`
	var id int64
	err := pool.QueryRow(withLimit(t, stepLimit), query, args.Kind(), testQueue, args,
		setup.state, setup.attempt, setup.attemptedIn, setup.scheduledIn).Scan(&id)
	if err != nil {
		t.Fatalf("insert a %s job: %v", setup.state, err)
	}
	return id
}

func insertAvailable(t *testing.T, pool *pgxpool.Pool, args jobArgs) int64 {
	t.Helper()
	return insertJob(t, pool, args, jobSetup{state: "available"})
}

// insertManyAvailable leaves one job per key, from 1 to count. The one of broken fails; with 0, none does.
func insertManyAvailable(t *testing.T, pool *pgxpool.Pool, count, broken int64) (keys []int64) {
	t.Helper()
	for key := int64(1); key <= count; key++ {
		insertAvailable(t, pool, jobArgs{Key: key, Broken: key == broken})
		keys = append(keys, key)
	}
	return keys
}

type jobRow struct {
	State       string
	Attempt     int
	ScheduledAt time.Time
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

func assertJobStates(t *testing.T, pool *pgxpool.Pool, when string, want map[string]int) {
	t.Helper()
	rows, err := pool.Query(withLimit(t, stepLimit), "SELECT state::text FROM river_job")
	if err != nil {
		t.Fatalf("%s query the state of the jobs: %v", when, err)
	}
	states, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s read the state of the jobs: %v", when, err)
	}
	got := map[string]int{}
	for _, state := range states {
		got[state]++
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("%s jobs in each state mismatch (-want +got):\n%s", when, diff)
	}
}

// holder is another session that keeps the job of a key waiting.
type holder struct{ tx pgx.Tx }

func hold(t *testing.T, pool *pgxpool.Pool, key int64) holder {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds key %d: %v", key, err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(context.WithoutCancel(t.Context())); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Logf("roll back at the end of the test: %v", err)
		}
	})
	if _, err := tx.Exec(withLimit(t, stepLimit), "SELECT pg_advisory_xact_lock($1)", key); err != nil {
		t.Fatalf("hold key %d: %v", key, err)
	}
	return holder{tx}
}

func (h holder) release(t *testing.T) {
	t.Helper()
	if err := h.tx.Rollback(withLimit(t, stepLimit)); err != nil {
		t.Fatalf("release the lock error = %v, want it still held", err)
	}
}

type drained struct {
	result queue.Result
	err    error
}

// startDrain runs Drain in the background on a pool of its own, as each lugen process does; the test does not end
// before it does.
func startDrain(ctx context.Context, t *testing.T, seen *recorder) <-chan drained {
	t.Helper()
	pool := connect(ctx, t)
	workers := river.NewWorkers()
	river.AddWorker(workers, &lockWorker{pool: pool, seen: seen})
	outcome := make(chan drained, 1)
	var running sync.WaitGroup
	running.Go(func() {
		result, err := queue.Drain(ctx, pool, testQueue, workers, slog.New(slog.DiscardHandler))
		outcome <- drained{result, err}
	})
	t.Cleanup(running.Wait)
	return outcome
}

func drain(t *testing.T, seen *recorder) drained {
	t.Helper()
	return <-startDrain(withLimit(t, drainLimit), t, seen)
}

// startBlockedDrain returns once a job of the drain is waiting for the lock of h.
func startBlockedDrain(ctx context.Context, t *testing.T, pool *pgxpool.Pool, h holder, seen *recorder) <-chan drained {
	t.Helper()
	const query = `
SELECT EXISTS (SELECT FROM pg_stat_activity WHERE $1::int4 = ANY(pg_blocking_pids(pid))) FROM pg_sleep(0.02)`
	pid := h.tx.Conn().PgConn().PID()
	limit, cancel := context.WithTimeout(ctx, stepLimit)
	defer cancel()
	outcome := startDrain(ctx, t, seen)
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

func (d drained) assert(t *testing.T, want queue.Result) {
	t.Helper()
	var wantErr error
	if want.Failed > 0 {
		wantErr = queue.ErrJobsFailed
	}
	if d.result != want || !errors.Is(d.err, wantErr) {
		t.Errorf("Drain() = %+v, error %v, want %+v, error %v", d.result, d.err, want, wantErr)
	}
}

func assertNotFinished(t *testing.T, pool *pgxpool.Pool, id int64) {
	t.Helper()
	if got := readJob(t, pool, id).State; slices.Contains([]string{"completed", "cancelled", "discarded"}, got) {
		t.Errorf("state of job %d = %q, want it not finished", id, got)
	}
}

// onceEach is the runs of jobs with those keys that ran a single time.
func onceEach(keys ...int64) map[int64]int {
	once := map[int64]int{}
	for _, key := range keys {
		once[key] = 1
	}
	return once
}
