//go:build integration

package filter_test

import (
	"errors"
	"testing"
	"time"

	"github.com/JuantoC/LuGen/internal/core/llm"
	"github.com/JuantoC/LuGen/internal/core/queue"
)

func TestCA18_AnyAnswerInBetweenKeepsTheDrainAsking(t *testing.T) {
	for _, tc := range []struct {
		name    string
		between reply
		notes   int
		asked   int
	}{
		// Two failures, an answer, two failures and an answer for each note still pending.
		{"a good answer", saysGood(t), 3, 7},
		{"an answer out of format", unstructured(), 2, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := scriptedClaude(t,
				unavailable(), unavailable(), tc.between, unavailable(), unavailable(), saysGood(t))
			items, jobs := seedManyQueued(t, pool, tc.notes)

			drain(t).require(t, queue.Result{Completed: tc.notes})

			assertStatus(t, pool, "filtered", items...)
			assertJobsCompleted(t, pool, jobs...)
			claude.assertRuns(t, tc.asked)
		})
	}
}

func (d drained) assertClaudeUnavailable(t *testing.T) {
	t.Helper()
	if !errors.Is(d.err, llm.ErrUnavailable) || errors.Is(d.err, queue.ErrJobsFailed) {
		t.Errorf("DrainOneByOne() error = %v, want llm.ErrUnavailable and not ErrJobsFailed", d.err)
	}
}

func TestCA19_QuestionsThatHangEndTheDrainAtTheThird(t *testing.T) {
	for _, tc := range []struct {
		name  string
		notes int
	}{{"more notes than questions", 5}, {"a single note", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			pool := emptyQueue(t)
			claude := installClaude(t, "", hang)
			items, jobs := seedManyQueued(t, pool, tc.notes)
			client := llm.Client{Timeout: 200 * time.Millisecond}

			got := waitDrained(t, startDrain(t.Context(), t, connect(t, nil), client))

			got.assertClaudeUnavailable(t)
			claude.assertRuns(t, 3)
			for _, item := range items {
				assertUntouched(t, pool, item)
			}
			assertJobsPending(t, pool, jobs...)
		})
	}
}
