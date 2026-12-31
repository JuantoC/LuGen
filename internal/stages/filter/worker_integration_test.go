//go:build integration

package filter_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/core/llm"
	"github.com/JuantoC/LuGen/internal/core/queue"
)

func countJobs(t *testing.T, pool *pgxpool.Pool, state string) int {
	t.Helper()
	var count int
	const query = "SELECT count(*) FROM river_job WHERE state::text = $1"
	if err := pool.QueryRow(withLimit(t, stepLimit), query, state).Scan(&count); err != nil {
		t.Fatalf("count the %s jobs: %v", state, err)
	}
	return count
}

func TestCA5_TheSecondNoteIsAskedOnceTheFirstIsSaved(t *testing.T) {
	pool := emptyQueue(t)
	repeated := answer{Kind: "discovery", Score: 5, Repeats: true, Reason: "Ya se contó."}
	claude := scriptedClaude(t, saysGood(t).held(), says(repeated.json(t)))
	first, firstJob := seedQueued(t, pool, ingestedNote().titled("Webb finds water"))
	second, secondJob := seedQueued(t, pool, ingestedNote().titled("Water found by Webb"))

	done := startDrain(t.Context(), t, connect(t, nil), llm.Client{Timeout: askLimit})
	waitQuestion(t, claude, done)
	running, waiting := countJobs(t, pool, "running"), countJobs(t, pool, "available")
	claude.assertRuns(t, 1)
	claude.release(t)

	waitDrained(t, done).require(t, queue.Result{Completed: 2})
	if running != 1 || waiting != 1 {
		t.Errorf("jobs during the first question = %d running and %d available, want 1 and 1", running, waiting)
	}
	claude.assertRuns(t, 2)
	asked := claude.call(t, 2).sent(t)
	// What the note says apart from its title is the same in both.
	want := sentText{
		Title: "Water found by Webb", PublishedAt: ingestedNote().publishedAt, Text: ingestedNote().body,
		CoveredTitles: []string{"Webb finds water"},
	}
	if diff := cmp.Diff(want, asked); diff != "" {
		t.Errorf("second question mismatch (-want +got):\n%s", diff)
	}
	assertStatus(t, pool, "filtered", first)
	assertStatus(t, pool, "rejected", second)
	assertJobsCompleted(t, pool, firstJob, secondJob)
}

func TestCA6_ASecondJobOfTheSameNoteChangesNothing(t *testing.T) {
	for _, tc := range decisionsOf("discovery") {
		t.Run(tc.status+", in a later drain", func(t *testing.T) {
			pool := emptyQueue(t)
			claude := answeringClaude(t, tc.said.json(t))
			item, firstJob := seedQueued(t, pool, ingestedNote())
			began := databaseTime(t, pool)
			drain(t).require(t, queue.Result{Completed: 1})
			assertDecided(t, pool, item, began, itemState{
				Status: tc.status, Reason: tc.reason, Judgments: []judgment{tc.said.savedAs(tc.status)},
			})
			before := readState(t, pool, item)
			secondJob := insertJob(t, pool, item, 0)

			drain(t).require(t, queue.Result{Completed: 1})

			assertState(t, pool, item, before)
			assertJobsCompleted(t, pool, firstJob, secondJob)
			claude.assertRuns(t, 1)
		})
		t.Run(tc.status+", in the same drain", func(t *testing.T) {
			pool := emptyQueue(t)
			claude := answeringClaude(t, tc.said.json(t))
			item, firstJob := seedQueued(t, pool, ingestedNote())
			secondJob := insertJob(t, pool, item, 0)
			began := databaseTime(t, pool)

			drain(t).require(t, queue.Result{Completed: 2})

			assertDecided(t, pool, item, began, itemState{
				Status: tc.status, Reason: tc.reason, Judgments: []judgment{tc.said.savedAs(tc.status)},
			})
			assertJobsCompleted(t, pool, firstJob, secondJob)
			claude.assertRuns(t, 1)
		})
	}
}

func TestCA7_ANoteOutOfIngestedStaysAsItIs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state itemState
	}{
		{"failed by hand", itemState{Status: "failed", Reason: "voice provider timeout"}},
		{"rejected by the ingestion", itemState{Status: "rejected", Reason: "text too short"}},
		{"filtered by dummy", itemState{Status: "filtered"}},
		{"scripted with its judgment", itemState{Status: "scripted", Judgments: []judgment{judgedAgo(day, 5)}}},
		{"published with its judgment", itemState{Status: "published", Judgments: []judgment{judgedAgo(day, 4)}}},
		{"failed with its judgment", itemState{
			Status: "failed", Reason: reasonNoAnswer, Judgments: []judgment{judgedAgo(day, 5)},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := answeringClaude(t, goodAnswer().json(t))
			moved := ingestedNote().in(tc.state.Status)
			moved.reason = tc.state.Reason
			item, job := seedQueued(t, pool, moved)
			for _, judged := range tc.state.Judgments {
				seedJudgment(t, pool, item, judged)
			}

			drain(t).require(t, queue.Result{Completed: 1})

			assertState(t, pool, item, tc.state)
			assertJobsCompleted(t, pool, job)
			claude.assertRuns(t, 0)
		})
	}
}

func TestCA7_ANoteDecidedByRunFilterIsNotAskedAgain(t *testing.T) {
	for _, tc := range decisionsOf("discovery") {
		t.Run(tc.status, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := answeringClaude(t, tc.said.json(t))
			item, job := seedQueued(t, pool, ingestedNote())
			mustProcess(t, pool, item, tc.status)
			before := readState(t, pool, item)

			drain(t).require(t, queue.Result{Completed: 1})

			assertState(t, pool, item, before)
			assertJobsCompleted(t, pool, job)
			claude.assertRuns(t, 1)
		})
	}
}

// lateRival commits before the worker has its answer, or once it is already writing.
type lateRival struct {
	rival
	whileSaving bool
}

func lateRivals() []lateRival {
	var all []lateRival
	for _, other := range rivals() {
		before, during := lateRival{rival: other}, lateRival{rival: other, whileSaving: true}
		before.name += " before the save"
		during.name += " during the save"
		all = append(all, before, during)
	}
	return all
}

// raceDrain lets the rival write while the drain waits for the answer that claude holds, and commit at its moment.
func raceDrain(t *testing.T, pool *pgxpool.Pool, claude fakeClaude, item int64, other lateRival) drained {
	t.Helper()
	draining := connect(t, map[string]string{"application_name": underTest})
	done := startDrain(t.Context(), t, draining, llm.Client{Timeout: askLimit})
	waitQuestion(t, claude, done)
	err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		other.write(t, tx, item)
		if other.whileSaving {
			claude.release(t)
			waitBlocked(t, pool)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("commit as another process: %v", err)
	}
	claude.release(t)
	return waitDrained(t, done)
}

func TestCA8_WhatAnotherProcessLeftDuringTheQuestionStays(t *testing.T) {
	for _, other := range lateRivals() {
		t.Run(other.name, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := scriptedClaude(t, saysGood(t).held())
			item, job := seedQueued(t, pool, ingestedNote())

			raceDrain(t, pool, claude, item, other).require(t, queue.Result{Completed: 1})

			assertState(t, pool, item, other.state)
			assertJobsCompleted(t, pool, job)
			claude.assertRuns(t, 1)
		})
	}
}

// seedLastAttempt stores a note whose job has only its last attempt left.
func seedLastAttempt(t *testing.T, pool *pgxpool.Pool) (item, job int64) {
	t.Helper()
	item = seedNote(t, pool, ingestedNote())
	return item, insertJob(t, pool, item, lastAttemptNext)
}

// assertDecidedLater drains again, once the job is due and Postgres works.
func assertDecidedLater(t *testing.T, pool *pgxpool.Pool, item, job int64) {
	t.Helper()
	makeDue(t, pool, job)
	drain(t).require(t, queue.Result{Completed: 1})
	assertStatus(t, pool, "filtered", item)
	assertJobsCompleted(t, pool, job)
}

func TestCA9_AJudgmentRejectedInTheLastAttemptKeepsItsJob(t *testing.T) {
	for _, write := range rejections() {
		t.Run(write.name, func(t *testing.T) {
			pool := emptyQueue(t)
			answeringClaude(t, goodAnswer().json(t))
			item, job := seedLastAttempt(t, pool)
			rejectWrites(t, pool, write.trigger)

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

// drainWithout drains while Postgres does not let the worker read that table.
func drainWithout(t *testing.T, pool *pgxpool.Pool, table string) drained {
	t.Helper()
	impatient := connect(t, map[string]string{"options": "-c lock_timeout=200ms"})
	var got drained
	err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), "LOCK TABLE "+pgx.Identifier{table}.Sanitize()); err != nil {
			return err
		}
		got = waitDrained(t, startDrain(t.Context(), t, impatient, llm.Client{Timeout: askLimit}))
		return nil
	})
	if err != nil {
		t.Fatalf("lock the table %s: %v", table, err)
	}
	return got
}

func TestCA9_AReadThatFailsInTheLastAttemptKeepsItsJob(t *testing.T) {
	for _, table := range []string{"content_items", "articles"} {
		t.Run(table, func(t *testing.T) {
			pool := emptyQueue(t)
			answeringClaude(t, goodAnswer().json(t))
			item, job := seedLastAttempt(t, pool)

			got := drainWithout(t, pool, table)

			got.require(t, queue.Result{Failed: 1})
			got.assertCause(t, "lock timeout")
			assertUntouched(t, pool, item)
			assertJobsPending(t, pool, job)

			assertDecidedLater(t, pool, item, job)
		})
	}
}

func TestCA10_AJobWaitingForClaudeHoldsNoConnection(t *testing.T) {
	pool := emptyQueue(t)
	single := connect(t, map[string]string{"pool_max_conns": "1"})
	claude := scriptedClaude(t, saysGood(t).held())
	item, job := seedQueued(t, pool, ingestedNote())
	began := databaseTime(t, pool)
	done := startDrain(t.Context(), t, single, llm.Client{Timeout: askLimit})
	waitQuestion(t, claude, done)

	if _, err := single.Exec(withLimit(t, stepLimit), "SELECT 1"); err != nil {
		t.Fatalf("query with the only connection while claude thinks, error = %v, want nil", err)
	}

	claude.release(t)
	waitDrained(t, done).require(t, queue.Result{Completed: 1})
	assertDecided(t, pool, item, began, itemState{
		Status: "filtered", Judgments: []judgment{goodAnswer().savedAs("filtered")},
	})
	assertJobsCompleted(t, pool, job)
}

func TestCA21_ADrainInterruptedInTheLastAttemptLosesNothing(t *testing.T) {
	pool := emptyQueue(t)
	claude := scriptedClaude(t, saysGood(t).held())
	item := seedNote(t, pool, ingestedNote())
	job := insertJob(t, pool, item, lastAttemptNext)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := startDrain(ctx, t, connect(t, nil), llm.Client{Timeout: askLimit})
	waitQuestion(t, claude, done)

	cancel()

	waitDrained(t, done).assertSomeError(t)
	assertUntouched(t, pool, item)
	assertJobsPending(t, pool, job)

	healthy := answeringClaude(t, goodAnswer().json(t))
	drain(t).require(t, queue.Result{Completed: 1})
	healthy.assertRuns(t, 1)
	assertStatus(t, pool, "filtered", item)
	assertJobsCompleted(t, pool, job)
}

func TestCA26_CoveredTitlesGoInTheOrderOfTheirJudgment(t *testing.T) {
	pool := emptyQueue(t)
	claude := answeringClaude(t, goodAnswer().json(t))
	newest, oldest, tied := judgedAgo(day, 5), judgedAgo(5*day, 5), judgedAgo(3*day, 5)
	seedJudged(t, pool, ingestedNote().titled("newest").in("filtered"), newest)
	var sameDate []int64
	for _, title := range []string{"tied 1", "tied 2", "tied 3"} {
		sameDate = append(sameDate, seedNote(t, pool, ingestedNote().titled(title).in("filtered")))
	}
	// Every row of the three tables lies in another order than its id: Postgres writes an updated row again, after
	// the others.
	for _, i := range []int{2, 0, 1} {
		seedJudgment(t, pool, sameDate[i], tied)
		execSQL(t, pool, "UPDATE content_items SET status = status WHERE id = $1", sameDate[i])
		execSQL(t, pool, "UPDATE articles SET title = title WHERE content_item_id = $1", sameDate[i])
	}
	seedJudged(t, pool, ingestedNote().titled("oldest").in("filtered"), oldest)
	seedQueued(t, pool, ingestedNote().titled("waiting"))
	// An index would give the rows by id, and hide a query that does not ask for that order.
	unordered := connect(t, map[string]string{
		"options": "-c enable_indexscan=off -c enable_bitmapscan=off -c enable_mergejoin=off",
	})

	done := startDrain(t.Context(), t, unordered, llm.Client{Timeout: askLimit})
	waitDrained(t, done).require(t, queue.Result{Completed: 1})

	want := []string{"oldest", "tied 1", "tied 2", "tied 3", "newest"}
	if diff := cmp.Diff(want, claude.call(t, 1).sent(t).CoveredTitles); diff != "" {
		t.Errorf("covered titles mismatch (-want +got):\n%s", diff)
	}
}

// assertAskedAgainSoon looks at the wait after each of the first questions.
func (f fakeClaude) assertAskedAgainSoon(t *testing.T, questions int) {
	t.Helper()
	const (
		retryWait = 2 * time.Second
		// overhead is what starting claude, saving the failure and looking for the job may add.
		overhead = 2 * time.Second
	)
	for n := 1; n <= questions; n++ {
		if gap := f.askedAt(t, n+1).Sub(f.askedAt(t, n)); gap > retryWait+overhead {
			t.Errorf("time from question %d to the next = %v, want at most %v of wait", n, gap, retryWait)
		}
	}
}

func TestCA11_AnAnswerOutOfFormatIsAskedAgainInTheSameDrain(t *testing.T) {
	for _, tc := range []struct {
		name string
		bad  []reply
	}{
		{"once without structured output", []reply{unstructured()}},
		{"once out of range", []reply{outOfRange()}},
		{"twice", []reply{unstructured(), outOfRange()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := scriptedClaude(t, append(tc.bad, saysGood(t))...)
			item, job := seedQueued(t, pool, ingestedNote())
			began := databaseTime(t, pool)

			drain(t).require(t, queue.Result{Completed: 1})

			assertDecided(t, pool, item, began, itemState{
				Status: "filtered", Judgments: []judgment{goodAnswer().savedAs("filtered")},
			})
			assertJobsCompleted(t, pool, job)
			claude.assertRuns(t, len(tc.bad)+1)
			claude.assertAskedAgainSoon(t, len(tc.bad))
		})
	}
}
