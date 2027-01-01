//go:build integration

package queue_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/JuantoC/LuGen/internal/core/queue"
)

func TestCA3_DrainRunsASingleJobAtOnce(t *testing.T) {
	pool := emptyQueue(t)
	seen := newRecorder()
	keys := insertManyAvailable(t, pool, 3, 0)
	first := hold(t, pool, 1)

	outcome := startBlockedDrain(withLimit(t, drainLimit), t, pool, first, seen)

	assertJobStates(t, pool, "during the first job,", map[string]int{"running": 1, "available": 2})
	first.release(t)
	(<-outcome).assert(t, queue.Result{Completed: 3})
	assertJobStates(t, pool, "after the drain,", map[string]int{"completed": 3})
	seen.assertRuns(t, onceEach(keys...))
}

func TestCA5_DrainDoesNotCountAJobDiscardedInAnEarlierRun(t *testing.T) {
	pool := emptyQueue(t)
	seen := newRecorder()
	old := insertJob(t, pool, jobArgs{Key: 1}, orphan(3, 3*time.Hour))
	// What the rescue of an earlier drain leaves of a job whose process died.
	execSQL(t, pool, `
UPDATE river_job SET state = 'discarded', finalized_at = now() - interval '1 hour',
	errors = ARRAY[jsonb_build_object('at', now() - interval '1 hour', 'attempt', 3, 'error', 'rescued', 'trace', '')]
WHERE id = $1`, old)
	job := insertAvailable(t, pool, jobArgs{Key: 2})

	drain(t, seen).assert(t, queue.Result{Completed: 1})

	assertJobState(t, pool, job, "completed")
	assertJobState(t, pool, old, "discarded")
	seen.assertRuns(t, onceEach(2))
}

func TestCA6_DrainProcessesJobsWhoseTimeHasCome(t *testing.T) {
	for _, setup := range []jobSetup{
		{state: "retryable", attempt: 1, attemptedIn: -2 * time.Minute, scheduledIn: -time.Minute},
		{state: "scheduled", scheduledIn: -time.Minute},
	} {
		t.Run(setup.state, func(t *testing.T) {
			pool := emptyQueue(t)
			seen := newRecorder()
			job := insertJob(t, pool, jobArgs{Key: 1}, setup)

			drain(t, seen).assert(t, queue.Result{Completed: 1})

			assertJobState(t, pool, job, "completed")
			seen.assertRuns(t, onceEach(1))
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
			job := insertJob(t, pool, jobArgs{Key: 1}, setup)
			before := readJob(t, pool, job)

			drain(t, newRecorder()).assert(t, queue.Result{})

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
	job := insertAvailable(t, pool, jobArgs{Key: 1})
	holding := hold(t, pool, 1)

	outcome := startBlockedDrain(withLimit(t, drainLimit), t, pool, holding, newRecorder())
	select {
	case got := <-outcome:
		t.Fatalf("Drain() = %+v, %v while its job was locked, want it to wait", got.result, got.err)
	case <-time.After(held):
	}
	holding.release(t)

	(<-outcome).assert(t, queue.Result{Completed: 1})
	assertJobState(t, pool, job, "completed")
}

func TestCA9_DrainGivesUpOnABlockedJobAtTheDeadline(t *testing.T) {
	const (
		// Enough to start the client and take both jobs: startBlockedDrain fails the test if it is not.
		patience  = 5 * time.Second
		stopLimit = 10 * time.Second
	)
	pool := emptyQueue(t)
	// A job that already failed must not turn the deadline into ErrJobsFailed.
	broken := insertAvailable(t, pool, jobArgs{Key: 1, Broken: true})
	blocked := insertAvailable(t, pool, jobArgs{Key: 2})
	holding := hold(t, pool, 2)

	giveUpAt := time.Now().Add(patience + stopLimit)
	outcome := startBlockedDrain(withLimit(t, patience), t, pool, holding, newRecorder())

	err := waitForDrain(t, outcome, holding, time.Until(giveUpAt))
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, queue.ErrJobsFailed) {
		t.Errorf("Drain() past its deadline error = %v, want context.DeadlineExceeded and not ErrJobsFailed", err)
	}
	holding.release(t)
	assertJobState(t, pool, broken, "cancelled")
	assertNotFinished(t, pool, blocked)
}

// waitForDrain gives the error of a drain that has to end while the lock is still held.
func waitForDrain(t *testing.T, outcome <-chan drained, holding holder, limit time.Duration) error {
	t.Helper()
	select {
	case got := <-outcome:
		return got.err
	case <-time.After(limit):
		// Lets Drain end, so that the test can too.
		holding.release(t)
		t.Fatalf("Drain() did not return in %v with its job locked", limit)
		return nil
	}
}

func TestCA10_DrainProcessesMoreJobsThanASearchBrings(t *testing.T) {
	const jobs = 25
	pool := emptyQueue(t)
	seen := newRecorder()
	keys := insertManyAvailable(t, pool, jobs, 4)

	got := drain(t, seen)

	got.assert(t, queue.Result{Completed: jobs - 1, Failed: 1})
	if got.err == nil || !strings.Contains(got.err.Error(), errBroken.Error()) {
		t.Errorf("Drain() error = %v, want one with the cause %q", got.err, errBroken)
	}
	assertJobStates(t, pool, "after the drain,", map[string]int{"completed": jobs - 1, "cancelled": 1})
	seen.assertRuns(t, onceEach(keys...))
}

func TestCA11_DrainCountsAJobWithUnreadableArgumentsAsFailed(t *testing.T) {
	pool := emptyQueue(t)
	seen := newRecorder()
	unreadable := insertAvailable(t, pool, jobArgs{Key: 1})
	execSQL(t, pool, `UPDATE river_job SET args = '{"key": "not a number"}' WHERE id = $1`, unreadable)
	valid := insertAvailable(t, pool, jobArgs{Key: 2})

	drain(t, seen).assert(t, queue.Result{Completed: 1, Failed: 1})

	assertJobState(t, pool, valid, "completed")
	if state := readJob(t, pool, unreadable).State; state == "completed" {
		t.Errorf("state of the job with unreadable arguments = %q, want it not completed", state)
	}
	seen.assertRuns(t, onceEach(2))
}

func TestCA12_DrainWaitsForTheRescueOfAnOrphanJob(t *testing.T) {
	for name, age := range map[string]time.Duration{
		"started two hours ago": 2 * time.Hour,
		// Less than the hour that River waits by default before it rescues a job.
		"started ten minutes ago": 10 * time.Minute,
	} {
		t.Run(name, func(t *testing.T) {
			pool := emptyQueue(t)
			seen := newRecorder()
			job := insertJob(t, pool, jobArgs{Key: 1}, orphan(1, age))

			drain(t, seen).assert(t, queue.Result{Completed: 1})

			assertJobState(t, pool, job, "completed")
			seen.assertRuns(t, onceEach(1))
		})
	}
}

func TestCA13_DrainReportsAnOrphanJobDiscardedByTheRescue(t *testing.T) {
	pool := emptyQueue(t)
	seen := newRecorder()
	job := insertJob(t, pool, jobArgs{Key: 1}, orphan(3, 2*time.Hour))

	drain(t, seen).assert(t, queue.Result{Failed: 1})

	assertJobState(t, pool, job, "discarded")
	seen.assertRuns(t, onceEach())
}

func TestCA14_TwoDrainsAtOnceCountEachJobOnce(t *testing.T) {
	const jobs = 20
	pool := emptyQueue(t)
	seen := newRecorder()
	keys := insertManyAvailable(t, pool, jobs, 4)
	holding := hold(t, pool, 1)

	first := startBlockedDrain(withLimit(t, time.Minute), t, pool, holding, seen)
	// The second one ends while the first still holds its job, so both overlap with everything it finishes.
	second := drain(t, seen)
	holding.release(t)

	second.assert(t, queue.Result{Completed: jobs - 2, Failed: 1})
	(<-first).assert(t, queue.Result{Completed: 1})
	seen.assertRuns(t, onceEach(keys...))
}

func TestCA15_TwoDrainsAtOnceCountAJobDiscardedByTheRescueOnce(t *testing.T) {
	pool := emptyQueue(t)
	job := insertJob(t, pool, jobArgs{Key: 1}, orphan(3, 2*time.Hour))

	ctx := withLimit(t, drainLimit)
	first, second := startDrain(ctx, t, newRecorder()), startDrain(ctx, t, newRecorder())
	a, b := <-first, <-second

	if a.result.Completed+b.result.Completed != 0 || a.result.Failed+b.result.Failed != 1 {
		t.Errorf("Drain() twice at once = %+v and %+v, want 0 completed and 1 failed in all", a.result, b.result)
	}
	assertOnlyOneFailed(t, a.err, b.err)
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
