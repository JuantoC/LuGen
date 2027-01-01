//go:build integration

package filter_test

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/core/llm"
	"github.com/JuantoC/LuGen/internal/core/queue"
)

// twoSaves is two processes that save at once, each with an answer that accepts its own note.
type twoSaves struct {
	pool                *pgxpool.Pool
	first, second       int64
	firstDone, lastDone <-chan outcome
	release             func()
}

// saveTwoAtOnce returns when the first process only has to commit and the second one waits for it.
func saveTwoAtOnce(t *testing.T, options string) twoSaves {
	t.Helper()
	pool := emptyDatabase(t)
	claude := scriptedClaude(t, saysGood(t).gated())
	s := twoSaves{
		pool:   pool,
		first:  seedNote(t, pool, ingestedNote().titled("Webb finds water")),
		second: seedNote(t, pool, ingestedNote().titled("Water found by Webb")),
	}
	s.release = holdCommit(t, pool, s.first)
	s.firstDone = start(t, connect(t, map[string]string{"application_name": otherProcess, "options": options}), s.first)
	waitRun(t, claude, 1, s.firstDone)
	s.lastDone = start(t, connect(t, map[string]string{"application_name": underTest, "options": options}), s.second)
	waitRun(t, claude, 2, s.lastDone)
	claude.open(t, 1)
	waitBlockedAs(t, pool, otherProcess, s.firstDone)
	claude.open(t, 2)
	waitBlockedAs(t, pool, underTest, s.lastDone)
	return s
}

func TestCA7_TheSecondOfTwoSavesIsNotSavedIfTheFirstCommits(t *testing.T) {
	for level, options := range isolationLevels() {
		t.Run(level, func(t *testing.T) {
			s := saveTwoAtOnce(t, options)

			s.release()

			waitOutcome(t, s.firstDone).require(t, "filtered")
			waitOutcome(t, s.lastDone).requireAcceptedMeanwhile(t)
			assertStatus(t, s.pool, "filtered", s.first)
			assertUntouched(t, s.pool, s.second)
		})
	}
}

func TestCA7_TheSecondOfTwoSavesIsSavedIfTheFirstRollsBack(t *testing.T) {
	for level, options := range isolationLevels() {
		t.Run(level, func(t *testing.T) {
			s := saveTwoAtOnce(t, options)

			execSQL(t, s.pool, `
SELECT pg_cancel_backend(pid) FROM pg_stat_activity WHERE application_name = $1 AND wait_event_type = 'Lock'`, otherProcess)

			if got := waitOutcome(t, s.firstDone); got.err == nil {
				t.Fatalf("the first process ended with %v, want its commit to fail", got)
			}
			waitOutcome(t, s.lastDone).require(t, "filtered")
			assertUntouched(t, s.pool, s.first)
			assertStatus(t, s.pool, "filtered", s.second)
		})
	}
}

func TestCA7_ADrainWaitsForTheOtherSaveAndAsksAgain(t *testing.T) {
	for level, options := range isolationLevels() {
		t.Run(level, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := scriptedClaude(t, saysGood(t), saysGood(t), says(repeatedAnswer().json(t)))
			finish := saveElsewhere(t, pool, ingestedNote().titled("Webb finds water"))
			item, job := seedQueued(t, pool, ingestedNote().titled("Water found by Webb"))
			draining := connect(t, map[string]string{"application_name": underTest, "options": options})
			done := startDrain(t.Context(), t, draining, llm.Client{Timeout: askLimit})
			waitBlockedAs(t, pool, underTest, done)

			finish()

			waitDrained(t, done).require(t, queue.Result{Completed: 1})
			claude.assertRuns(t, 3)
			if diff := cmp.Diff([]string{"Webb finds water"}, claude.call(t, 3).sent(t).CoveredTitles); diff != "" {
				t.Errorf("covered titles of the second question mismatch (-want +got):\n%s", diff)
			}
			assertStatus(t, pool, "rejected", item)
			assertJobsCompleted(t, pool, job)
		})
	}
}

func TestCA8_ANewNoteWithTheTitleOfACoveredOneIsNew(t *testing.T) {
	pool := emptyDatabase(t)
	claude := scriptedClaude(t, saysGood(t).gated())
	same := ingestedNote().titled("NASA news of the week")
	seedJudged(t, pool, same.in("filtered"), judgedAgo(day, 5))
	item := seedNote(t, pool, ingestedNote())
	done := start(t, pool, item)
	waitRun(t, claude, 1, done)

	acceptElsewhere(t, pool, same)
	claude.open(t, 1)

	waitOutcome(t, done).requireAcceptedMeanwhile(t)
	if diff := cmp.Diff([]string{same.title}, claude.call(t, 1).sent(t).CoveredTitles); diff != "" {
		t.Errorf("covered titles of the question mismatch (-want +got):\n%s", diff)
	}
	assertUntouched(t, pool, item)
	claude.assertRuns(t, 1)
}

func TestCA9_ACoveredNoteThatNoLongerCountsDoesNotStopTheSave(t *testing.T) {
	for _, status := range []string{"rejected", "ingested"} {
		for _, by := range callers() {
			t.Run(by.name+", covered note now "+status, func(t *testing.T) {
				pool := emptyQueue(t)
				claude := scriptedClaude(t, saysGood(t).gated())
				seedJudged(t, pool, ingestedNote().titled("still accepted").in("filtered"), judgedAgo(2*day, 5))
				covered := seedJudged(t, pool, ingestedNote().titled("accepted until now").in("filtered"), judgedAgo(day, 5))
				item := seedNote(t, pool, ingestedNote())
				began := databaseTime(t, pool)
				done := by.start(t, pool, item)
				waitRun(t, claude, 1, done)

				moveByHand(t, pool, covered, status, "")
				claude.open(t, 1)

				waitEnded(t, done)
				claude.assertRuns(t, 1)
				assertDecided(t, pool, item, began, itemState{
					Status: "filtered", Judgments: []judgment{goodAnswer().savedAs("filtered")},
				})
			})
		}
	}
}

func twoRejections() []decision {
	return []decision{
		{said: repeatedAnswer(), status: "rejected", reason: reasonRepeated},
		{said: answer{Kind: "other", Score: 2, Reason: "Poca historia."}, status: "rejected", reason: reasonLowScore},
	}
}

func TestCA10_ARejectionIsSavedAlthoughAnotherNoteWasAccepted(t *testing.T) {
	for _, tc := range twoRejections() {
		for _, by := range callers() {
			t.Run(by.name+", "+tc.reason, func(t *testing.T) {
				pool := emptyQueue(t)
				claude := scriptedClaude(t, says(tc.said.json(t)).gated())
				item := seedNote(t, pool, ingestedNote())
				began := databaseTime(t, pool)
				done := by.start(t, pool, item)
				waitRun(t, claude, 1, done)

				acceptElsewhere(t, pool, ingestedNote().titled("accepted meanwhile"))
				claude.open(t, 1)

				waitEnded(t, done)
				claude.assertRuns(t, 1)
				assertDecided(t, pool, item, began, itemState{
					Status: tc.status, Reason: tc.reason, Judgments: []judgment{tc.said.savedAs(tc.status)},
				})
			})
		}
	}
}

func TestCA10_ARejectionDoesNotWaitForAnotherSave(t *testing.T) {
	for _, tc := range twoRejections() {
		for _, by := range callers() {
			t.Run(by.name+", "+tc.reason, func(t *testing.T) {
				pool := emptyQueue(t)
				claude := scriptedClaude(t, saysGood(t), says(tc.said.json(t)))
				finish := saveElsewhere(t, pool, ingestedNote().titled("being accepted"))
				item := seedNote(t, pool, ingestedNote())
				began := databaseTime(t, pool)

				waitEnded(t, by.start(t, pool, item))

				claude.assertRuns(t, 2)
				assertDecided(t, pool, item, began, itemState{
					Status: tc.status, Reason: tc.reason, Judgments: []judgment{tc.said.savedAs(tc.status)},
				})
				finish()
			})
		}
	}
}

func TestCA11_ANoteAcceptedInAnotherProfileDoesNotStopTheSave(t *testing.T) {
	for _, by := range callers() {
		t.Run(by.name, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := scriptedClaude(t, saysGood(t).gated())
			item := seedNote(t, pool, ingestedNote())
			done := by.start(t, pool, item)
			waitRun(t, claude, 1, done)

			acceptElsewhere(t, pool, ingestedNote().of(fitness))
			claude.open(t, 1)

			waitEnded(t, done)
			claude.assertRuns(t, 1)
			assertStatus(t, pool, "filtered", item)
		})
	}
}

func TestCA11_ASaveDoesNotWaitForTheOneOfAnotherProfile(t *testing.T) {
	for _, by := range callers() {
		t.Run(by.name, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := scriptedClaude(t, saysGood(t))
			finish := saveElsewhere(t, pool, ingestedNote().of(fitness))
			item := seedNote(t, pool, ingestedNote())

			waitEnded(t, by.start(t, pool, item))

			claude.assertRuns(t, 2)
			assertStatus(t, pool, "filtered", item)
			finish()
		})
	}
}

// decidedElsewhere are the ways in which another process may leave the note that is being asked about.
func decidedElsewhere() []rival {
	return append(rivals(), rival{"accepted", itemState{
		Status: "filtered", Judgments: []judgment{judgedAgo(time.Minute, 5)},
	}})
}

// decideBoth is another process that decides the note and accepts one more of the profile.
func decideBoth(t *testing.T, pool *pgxpool.Pool, item int64, other rival) {
	t.Helper()
	err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		other.write(t, tx, item)
		return nil
	})
	if err != nil {
		t.Fatalf("commit as another process: %v", err)
	}
	acceptElsewhere(t, pool, ingestedNote().titled("accepted meanwhile"))
}

func TestCA13_RunReportsTheDecisionOfTheOtherProcess(t *testing.T) {
	for _, other := range decidedElsewhere() {
		t.Run(other.name, func(t *testing.T) {
			pool := emptyDatabase(t)
			claude := scriptedClaude(t, saysGood(t).gated())
			item := seedNote(t, pool, ingestedNote())
			done := start(t, pool, item)
			waitRun(t, claude, 1, done)

			decideBoth(t, pool, item, other)
			claude.open(t, 1)

			waitOutcome(t, done).require(t, other.state.Status)
			assertState(t, pool, item, other.state)
			claude.assertRuns(t, 1)
		})
	}
}

func TestCA13_DrainCompletesAJobThatTheOtherProcessDecided(t *testing.T) {
	for _, other := range decidedElsewhere() {
		t.Run(other.name, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := scriptedClaude(t, saysGood(t).gated())
			item, job := seedQueued(t, pool, ingestedNote())
			done := startDrain(t.Context(), t, pool, llm.Client{Timeout: askLimit})
			waitRun(t, claude, 1, done)

			decideBoth(t, pool, item, other)
			claude.open(t, 1)

			waitDrained(t, done).require(t, queue.Result{Completed: 1})
			assertState(t, pool, item, other.state)
			assertJobsCompleted(t, pool, job)
			claude.assertRuns(t, 1)
		})
	}
}

func outdatingTitles() []string {
	return []string{"accepted first", "accepted second"}
}

// outdateAnswers accepts another note with each title of outdatingTitles while a run of claude has the question, starting with the given
// one, and returns the run that is left waiting for its answer.
func outdateAnswers(t *testing.T, pool *pgxpool.Pool, claude fakeClaude, done <-chan drained, next int) int {
	t.Helper()
	waitRun(t, claude, next, done)
	for _, title := range outdatingTitles() {
		acceptElsewhere(t, pool, ingestedNote().titled(title))
		claude.open(t, next)
		next++
		waitRun(t, claude, next, done)
	}
	return next
}

func TestCA14_AJudgmentOutOfDateNeverUsesUpTheLastAttempt(t *testing.T) {
	for _, tc := range []struct {
		name         string
		usedAttempts int
		before       []reply
	}{
		{"attempts already used", lastAttemptNext, nil},
		{"questions without an answer", 0, []reply{unstructured(), unstructured()}},
		{"questions without claude", lastAttemptNext, []reply{unavailable(), unavailable()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := scriptedClaude(t, append(tc.before, saysGood(t).gated())...)
			item := seedNote(t, pool, ingestedNote())
			job := insertJob(t, pool, item, tc.usedAttempts)
			began := databaseTime(t, pool)
			done := startDrain(t.Context(), t, pool, llm.Client{Timeout: askLimit})

			last := outdateAnswers(t, pool, claude, done, len(tc.before)+1)
			assertUntouched(t, pool, item)
			claude.open(t, last)

			waitDrained(t, done).require(t, queue.Result{Completed: 1})

			claude.assertRuns(t, last)
			if diff := cmp.Diff(outdatingTitles(), claude.call(t, last).sent(t).CoveredTitles); diff != "" {
				t.Errorf("covered titles of the last question mismatch (-want +got):\n%s", diff)
			}
			assertDecided(t, pool, item, began, itemState{
				Status: "filtered", Judgments: []judgment{goodAnswer().savedAs("filtered")},
			})
			assertJobsCompleted(t, pool, job)
		})
	}
}

func TestCA15_AJudgmentOutOfDateKeepsTheOldOne(t *testing.T) {
	t.Run("run", func(t *testing.T) {
		pool := emptyDatabase(t)
		claude := scriptedClaude(t, saysGood(t).gated())
		item, before := seedSentBack(t, pool)
		done := start(t, pool, item)
		waitRun(t, claude, 1, done)

		acceptElsewhere(t, pool, ingestedNote().titled("accepted meanwhile"))
		claude.open(t, 1)

		waitOutcome(t, done).requireAcceptedMeanwhile(t)
		assertState(t, pool, item, before)
	})
	t.Run("drain, until the next answer", func(t *testing.T) {
		pool := emptyQueue(t)
		claude := scriptedClaude(t, saysGood(t).gated())
		item, before := seedSentBack(t, pool)
		insertJob(t, pool, item, 0)
		done := startDrain(t.Context(), t, pool, llm.Client{Timeout: askLimit})
		waitRun(t, claude, 1, done)

		acceptElsewhere(t, pool, ingestedNote().titled("accepted meanwhile"))
		claude.open(t, 1)

		waitRun(t, claude, 2, done)
		assertState(t, pool, item, before)
		claude.open(t, 2)
		waitDrained(t, done).require(t, queue.Result{Completed: 1})
		assertStatus(t, pool, "filtered", item)
	})
}

// useOnlyConnection fails if what waits for claude holds the connection of the pool.
func useOnlyConnection(t *testing.T, single *pgxpool.Pool) {
	t.Helper()
	if _, err := single.Exec(withLimit(t, stepLimit), "SELECT 1"); err != nil {
		t.Fatalf("query with the only connection while claude thinks, error = %v, want nil", err)
	}
}

func TestCA16_RunSavesWithASingleConnection(t *testing.T) {
	pool := emptyDatabase(t)
	single := connect(t, map[string]string{"pool_max_conns": "1"})
	claude := scriptedClaude(t, saysGood(t).gated())
	seedJudged(t, pool, ingestedNote().titled("accepted before").in("filtered"), judgedAgo(day, 5))
	item := seedNote(t, pool, ingestedNote())
	done := start(t, single, item)
	waitRun(t, claude, 1, done)
	useOnlyConnection(t, single)

	claude.open(t, 1)

	waitOutcome(t, done).require(t, "filtered")
	assertStatus(t, pool, "filtered", item)
}

func TestCA16_DrainAsksAgainAndSavesWithASingleConnection(t *testing.T) {
	pool := emptyQueue(t)
	single := connect(t, map[string]string{"pool_max_conns": "1"})
	claude := scriptedClaude(t, saysGood(t).gated())
	item, job := seedQueued(t, pool, ingestedNote())
	done := startDrain(t.Context(), t, single, llm.Client{Timeout: askLimit})
	waitRun(t, claude, 1, done)
	useOnlyConnection(t, single)

	acceptElsewhere(t, pool, ingestedNote().titled("accepted meanwhile"))
	claude.open(t, 1)

	waitRun(t, claude, 2, done)
	useOnlyConnection(t, single)
	claude.open(t, 2)
	waitDrained(t, done).require(t, queue.Result{Completed: 1})
	assertStatus(t, pool, "filtered", item)
	assertJobsCompleted(t, pool, job)
}
