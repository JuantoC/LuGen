//go:build integration

package filter_test

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/core/queue"
	"github.com/JuantoC/LuGen/internal/stages/filter"
)

func TestCA13_TheThirdAnswerOutOfFormatDoesNotUndoAnotherProcess(t *testing.T) {
	for _, other := range lateRivals() {
		t.Run(other.name, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := scriptedClaude(t, unstructured(), unstructured(), unstructured().held())
			item, _ := seedQueued(t, pool, ingestedNote())

			raceDrain(t, pool, claude, item, other)

			assertState(t, pool, item, other.state)
			claude.assertRuns(t, 3)
		})
	}
}

// hopeless is an ingested note that no question can decide.
type hopeless struct {
	name, reason string
	seed         func(t *testing.T, pool *pgxpool.Pool) int64
}

func seedWithoutArticle(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	const query = "INSERT INTO content_items (status) VALUES ('ingested') RETURNING id"
	if err := pool.QueryRow(t.Context(), query).Scan(&id); err != nil {
		t.Fatalf("seed an item without an article: %v", err)
	}
	return id
}

func seedOf(profile string) func(t *testing.T, pool *pgxpool.Pool) int64 {
	return func(t *testing.T, pool *pgxpool.Pool) int64 {
		t.Helper()
		return seedNote(t, pool, ingestedNote().of(profile))
	}
}

func everyHopeless() []hopeless {
	return []hopeless{
		{"without an article", "no article", seedWithoutArticle},
		{"of an unknown profile", "unknown profile", seedOf(gone)},
		{"of a profile without a filter", "no filter in the profile", seedOf(plain)},
	}
}

func TestCA14_AHopelessNoteFailsAtOnceAndTheRestGoOn(t *testing.T) {
	for _, tc := range everyHopeless() {
		t.Run(tc.name, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := answeringClaude(t, goodAnswer().json(t))
			item := tc.seed(t, pool)
			job := insertJob(t, pool, item, 0)
			healthy, healthyJob := seedQueued(t, pool, ingestedNote().titled("healthy"))

			drain(t).require(t, queue.Result{Completed: 1, Failed: 1})

			assertState(t, pool, item, itemState{Status: "failed", Reason: tc.reason})
			assertJobCancelledAtOnce(t, pool, job)
			assertStatus(t, pool, "filtered", healthy)
			assertJobsCompleted(t, pool, healthyJob)
			claude.assertRuns(t, 1)
		})
	}
}

func TestCA15_AJobOfAMissingItemIsCancelledAndTheRestGoOn(t *testing.T) {
	pool := emptyQueue(t)
	claude := answeringClaude(t, goodAnswer().json(t))
	job := insertJob(t, pool, missingItem, 0)
	healthy, healthyJob := seedQueued(t, pool, ingestedNote())

	got := drain(t)

	got.require(t, queue.Result{Completed: 1, Failed: 1})
	got.assertCause(t, filter.ErrItemNotFound.Error())
	assertJobCancelledAtOnce(t, pool, job)
	assertStatus(t, pool, "filtered", healthy)
	assertJobsCompleted(t, pool, healthyJob)
	claude.assertRuns(t, 1)
}

// seedAcceptedBefore stores a note that was accepted and that a person returned to ingested.
func seedAcceptedBefore(t *testing.T, pool *pgxpool.Pool, n note) (int64, judgment) {
	t.Helper()
	old := judgedAgo(time.Hour, 5)
	return seedJudged(t, pool, n, old), old
}

func TestCA28_AFailedNoteLosesItsOldJudgmentAndNoLongerCovers(t *testing.T) {
	pool := emptyQueue(t)
	seedJudged(t, pool, ingestedNote().titled("still accepted").in("filtered"), judgedAgo(day, 5))
	item, _ := seedAcceptedBefore(t, pool, ingestedNote().titled("sent back"))
	insertJob(t, pool, item, 0)
	badly := scriptedClaude(t, unstructured())
	drain(t).require(t, queue.Result{Failed: 1})
	badly.assertRuns(t, 3)
	assertState(t, pool, item, itemState{Status: "failed", Reason: reasonNoAnswer})

	claude := answeringClaude(t, goodAnswer().json(t))
	seedQueued(t, pool, ingestedNote().titled("the same story again"))
	drain(t).require(t, queue.Result{Completed: 1})

	if diff := cmp.Diff([]string{"still accepted"}, claude.call(t, 1).sent(t).CoveredTitles); diff != "" {
		t.Errorf("covered titles of the next question mismatch (-want +got):\n%s", diff)
	}
}

func TestCA28_AHopelessNoteAlsoLosesItsOldJudgment(t *testing.T) {
	pool := emptyQueue(t)
	claude := answeringClaude(t, goodAnswer().json(t))
	item, _ := seedAcceptedBefore(t, pool, ingestedNote().of(plain))
	insertJob(t, pool, item, 0)

	drain(t).require(t, queue.Result{Failed: 1})

	assertState(t, pool, item, itemState{Status: "failed", Reason: "no filter in the profile"})
	claude.assertRuns(t, 0)
}

const (
	rejectFailing = `CREATE TRIGGER reject_write BEFORE UPDATE ON content_items
FOR EACH ROW WHEN (NEW.status = 'failed') EXECUTE FUNCTION reject_write()`
	rejectFailingCommit = `CREATE CONSTRAINT TRIGGER reject_write AFTER UPDATE ON content_items
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.status = 'failed') EXECUTE FUNCTION reject_write()`
	rejectForgetting = `CREATE TRIGGER reject_write BEFORE DELETE ON filter_results
FOR EACH ROW EXECUTE FUNCTION reject_write()`
)

func TestCA28_TheOldJudgmentGoesInTheSameTransactionAsTheStatus(t *testing.T) {
	for _, write := range []rejection{
		{"the commit of the status", rejectFailingCommit},
		{"the removal of the judgment", rejectForgetting},
	} {
		t.Run(write.name, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := scriptedClaude(t, unstructured())
			item, old := seedAcceptedBefore(t, pool, ingestedNote())
			insertJob(t, pool, item, lastAttemptNext)
			rejectWrites(t, pool, write.trigger)

			drain(t)

			claude.assertRuns(t, 1)
			assertState(t, pool, item, itemState{Status: "ingested", Judgments: []judgment{old}})
		})
	}
}

// assertNotDueInThisDrain compares with the longest that a drain runs: other notes may keep it alive until then.
func assertNotDueInThisDrain(t *testing.T, pool *pgxpool.Pool, job int64) {
	t.Helper()
	const longestDrain = 5 * time.Minute
	var wait time.Duration
	const query = "SELECT scheduled_at - now() FROM river_job WHERE id = $1"
	if err := pool.QueryRow(withLimit(t, stepLimit), query, job).Scan(&wait); err != nil {
		t.Fatalf("read when job %d is due: %v", job, err)
	}
	if wait <= longestDrain {
		t.Errorf("job %d is due in %v, want more than the %v of a drain", job, wait, longestDrain)
	}
}

func TestCA29_ALastAttemptThatCannotBeSavedKeepsItsJob(t *testing.T) {
	for _, tc := range []struct {
		name, trigger string
		later         reply
		want          string
	}{
		{"the change of status, and later decided", rejectFailing, saysGood(t), "filtered"},
		{"the commit, and later failed", rejectFailingCommit, unstructured(), "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := scriptedClaude(t, unstructured())
			item, job := seedLastAttempt(t, pool)
			rejectWrites(t, pool, tc.trigger)

			got := drain(t)

			got.require(t, queue.Result{Failed: 1})
			got.assertCause(t, rejectedByTheTest)
			claude.assertRuns(t, 1)
			assertUntouched(t, pool, item)
			assertJobsPending(t, pool, job)
			assertNotDueInThisDrain(t, pool, job)

			acceptWrites(t, pool)
			makeDue(t, pool, job)
			scriptedClaude(t, tc.later)
			drain(t)
			assertStatus(t, pool, tc.want, item)
		})
	}
}

func TestCA30_AHopelessNoteThatCannotBeSavedKeepsItsJob(t *testing.T) {
	for _, tc := range everyHopeless() {
		t.Run(tc.name, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := answeringClaude(t, goodAnswer().json(t))
			item := tc.seed(t, pool)
			job := insertJob(t, pool, item, 0)
			rejectWrites(t, pool, rejectFailing)

			got := drain(t)

			got.require(t, queue.Result{Failed: 1})
			got.assertCause(t, rejectedByTheTest)
			assertUntouched(t, pool, item)
			assertJobsPending(t, pool, job)

			acceptWrites(t, pool)
			makeDue(t, pool, job)
			drain(t).require(t, queue.Result{Failed: 1})
			assertState(t, pool, item, itemState{Status: "failed", Reason: tc.reason})
			if state := readJob(t, pool, job).State; state != "cancelled" {
				t.Errorf("state of the job = %q, want \"cancelled\"", state)
			}
			claude.assertRuns(t, 0)
		})
	}
}
