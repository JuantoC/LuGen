//go:build integration

package filter_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/JuantoC/LuGen/internal/core/llm"
	"github.com/JuantoC/LuGen/internal/core/profiles"
	"github.com/JuantoC/LuGen/internal/core/queue"
	"github.com/JuantoC/LuGen/internal/stages/filter"
)

const (
	// drainLimit bounds a whole drain, with its retries and the time that stopping takes.
	drainLimit = 30 * time.Second

	missingItem int64 = math.MaxInt64

	// plain is a profile without a filter section, and gone one that is not loaded.
	plain = "plain"
	gone  = "gone"

	reasonNoAnswer = "no structured answer"

	// lastAttemptNext is the attempt number of a job whose next attempt is the third and last one.
	lastAttemptNext = 2
)

// emptyQueue gives the migrated database without items, jobs, nor the elected River leader of any earlier test.
func emptyQueue(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := emptyDatabase(t)
	execSQL(t, pool, "TRUNCATE river_job, river_leader")
	return pool
}

// insertJob leaves in the queue a job for the item that has already used those attempts.
func insertJob(t *testing.T, pool *pgxpool.Pool, itemID int64, usedAttempts int) int64 {
	t.Helper()
	const query = `
INSERT INTO river_job (kind, queue, max_attempts, args, attempt, attempted_at, scheduled_at)
VALUES ('filter', 'filter', 3, jsonb_build_object('item_id', $1::bigint), $2::int,
	CASE WHEN $2::int > 0 THEN now() - interval '1 minute' END, now() - interval '1 second')
RETURNING id`
	var id int64
	if err := pool.QueryRow(t.Context(), query, itemID, usedAttempts).Scan(&id); err != nil {
		t.Fatalf("insert the job of item %d: %v", itemID, err)
	}
	return id
}

// seedQueued stores a note and its new job.
func seedQueued(t *testing.T, pool *pgxpool.Pool, n note) (item, job int64) {
	t.Helper()
	item = seedNote(t, pool, n)
	return item, insertJob(t, pool, item, 0)
}

func seedManyQueued(t *testing.T, pool *pgxpool.Pool, count int) (items, jobs []int64) {
	t.Helper()
	for i := range count {
		item, job := seedQueued(t, pool, ingestedNote().titled(fmt.Sprintf("Story number %d", i+1)))
		items, jobs = append(items, item), append(jobs, job)
	}
	return items, jobs
}

type jobRow struct {
	State   string
	Attempt int
}

func readJob(t *testing.T, pool *pgxpool.Pool, id int64) jobRow {
	t.Helper()
	var job jobRow
	const query = "SELECT state::text, attempt FROM river_job WHERE id = $1"
	if err := pool.QueryRow(withLimit(t, stepLimit), query, id).Scan(&job.State, &job.Attempt); err != nil {
		t.Fatalf("read job %d: %v", id, err)
	}
	return job
}

func assertJobsCompleted(t *testing.T, pool *pgxpool.Pool, ids ...int64) {
	t.Helper()
	for _, id := range ids {
		if got := readJob(t, pool, id).State; got != "completed" {
			t.Errorf("state of job %d = %q, want \"completed\"", id, got)
		}
	}
}

func assertStatus(t *testing.T, pool *pgxpool.Pool, want string, items ...int64) {
	t.Helper()
	for _, item := range items {
		if got := readState(t, pool, item).Status; got != want {
			t.Errorf("status of item %d = %q, want %q", item, got, want)
		}
	}
}

func assertJobsPending(t *testing.T, pool *pgxpool.Pool, ids ...int64) {
	t.Helper()
	for _, id := range ids {
		if got := readJob(t, pool, id).State; !slices.Contains([]string{"available", "retryable", "scheduled"}, got) {
			t.Errorf("state of job %d = %q, want it waiting in the queue for a later run", id, got)
		}
	}
}

func assertJobCancelledAtOnce(t *testing.T, pool *pgxpool.Pool, id int64) {
	t.Helper()
	if got, want := readJob(t, pool, id), (jobRow{State: "cancelled", Attempt: 1}); got != want {
		t.Errorf("job %d = %+v, want %+v", id, got, want)
	}
}

// makeDue is the time passing until the job can run again.
func makeDue(t *testing.T, pool *pgxpool.Pool, id int64) {
	t.Helper()
	execSQL(t, pool, "UPDATE river_job SET state = 'available', scheduled_at = now() WHERE id = $1", id)
}

type drained struct {
	result queue.Result
	err    error
}

// String shows the text of the error: fmt prints only its address inside a struct.
func (d drained) String() string {
	return fmt.Sprintf("%+v, error %v", d.result, d.err)
}

// startDrain drains the queue of filter in the background as a lugen process does, over that pool. The test does not
// end before it does.
func startDrain(ctx context.Context, t *testing.T, pool *pgxpool.Pool, client llm.Client) <-chan drained {
	t.Helper()
	ctx, stop := context.WithCancelCause(ctx)
	loaded := append(loadedProfiles(), profiles.Profile{Name: plain, Topic: "gardening", Language: "es"})
	workers := river.NewWorkers()
	river.AddWorker(workers, filter.NewWorker(pool, client, loaded, stop))
	done := make(chan drained, 1)
	var running sync.WaitGroup
	running.Go(func() {
		result, err := queue.DrainOneByOne(ctx, pool, filter.QueueName, workers, slog.New(slog.DiscardHandler))
		done <- drained{result, err}
	})
	t.Cleanup(func() {
		stop(nil)
		running.Wait()
	})
	return done
}

func waitDrained(t *testing.T, done <-chan drained) drained {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(drainLimit):
		t.Fatalf("DrainOneByOne() did not end within %v", drainLimit)
		return drained{}
	}
}

// drain runs a whole drain on a pool of its own.
func drain(t *testing.T) drained {
	t.Helper()
	return waitDrained(t, startDrain(t.Context(), t, connect(t, nil), llm.Client{Timeout: askLimit}))
}

func (d drained) require(t *testing.T, want queue.Result) {
	t.Helper()
	var wantErr error
	if want.Failed > 0 {
		wantErr = queue.ErrJobsFailed
	}
	if d.result != want || !errors.Is(d.err, wantErr) {
		t.Fatalf("DrainOneByOne() = %+v, error %v, want %+v, error %v", d.result, d.err, want, wantErr)
	}
}

func (d drained) assertCause(t *testing.T, want string) {
	t.Helper()
	if d.err == nil || !strings.Contains(d.err.Error(), want) {
		t.Errorf("DrainOneByOne() error = %v, want one with the cause %q", d.err, want)
	}
}

func (d drained) assertSomeError(t *testing.T) {
	t.Helper()
	if d.err == nil {
		t.Errorf("DrainOneByOne() = %+v without an error, want one", d.result)
	}
}

// reply is what the fake claude does in one run.
type reply struct {
	out   string
	steps []string
}

func says(structuredOutput string) reply {
	return reply{out: envelope(structuredOutput), steps: []string{"exit 0"}}
}

func saysGood(t *testing.T) reply {
	t.Helper()
	return says(goodAnswer().json(t))
}

// unstructured is what claude -p prints when it does not meet the format (docs/fase-3-filtro.md §4).
func unstructured() reply {
	const out = `{"type":"result","subtype":"success","is_error":false,"result":"I could not follow the format."}`
	return reply{out: out, steps: []string{"exit 0"}}
}

func outOfRange() reply {
	return says(`{"kind":"discovery","score":6,"repeats":false,"reason":"ok"}`)
}

func unavailable() reply {
	return reply{out: notLoggedIn, steps: []string{exit1}}
}

// held is the same reply, given only when the test calls release.
func (r reply) held() reply {
	r.steps = append([]string{waitRelease}, r.steps...)
	return r
}

// scriptedClaude gives one reply per run, in that order, and repeats the last one from then on.
func scriptedClaude(t *testing.T, replies ...reply) fakeClaude {
	t.Helper()
	var steps strings.Builder
	steps.WriteString("case $n in\n")
	for i, r := range replies {
		pattern := fmt.Sprint(i + 1)
		if i == len(replies)-1 {
			pattern = "*"
		}
		// The steps that hold the answer go before it, and the last one is the exit.
		before, exit := r.steps[:len(r.steps)-1], r.steps[len(r.steps)-1]
		fmt.Fprintf(&steps, "%s)\n%s\ncat \"$rec/reply%d\"\n%s ;;\n", pattern, strings.Join(before, "\n"), i+1, exit)
	}
	steps.WriteString("esac")
	fake := installClaude(t, "", steps.String())
	for i, r := range replies {
		fake.write(t, fmt.Sprintf("reply%d", i+1), r.out)
	}
	return fake
}

// askedAt is when the n-th run of claude began, from 1.
func (f fakeClaude) askedAt(t *testing.T, n int) time.Time {
	t.Helper()
	info, err := os.Stat(filepath.Join(f.rec, fmt.Sprintf("args%d", n)))
	if err != nil {
		t.Fatalf("claude left no record of its run %d: %v", n, err)
	}
	return info.ModTime()
}
