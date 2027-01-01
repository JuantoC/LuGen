//go:build integration

package filter_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/core/llm"
	"github.com/JuantoC/LuGen/internal/stages/filter"
)

// underTest is the application_name of the sessions of the filter, to find them in pg_stat_activity.
const underTest = "filter-under-test"

// start filters the item in the background. The test does not end before it does.
func start(t *testing.T, pool *pgxpool.Pool, itemID int64) <-chan outcome {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done, ended := make(chan outcome, 1), make(chan struct{})
	go func() {
		defer close(ended)
		done <- process(ctx, pool, itemID)
	}()
	t.Cleanup(func() {
		cancel()
		<-ended
	})
	return done
}

func waitOutcome(t *testing.T, done <-chan outcome) outcome {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(stepLimit):
		t.Fatalf("Process() did not end within %v", stepLimit)
		return outcome{}
	}
}

// waitBlocked waits until a session of the filter waits for a lock.
func waitBlocked(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	const query = `
SELECT EXISTS (SELECT FROM pg_stat_activity WHERE application_name = $1 AND wait_event_type = 'Lock')
FROM pg_sleep(0.02)`
	ctx := withLimit(t, stepLimit)
	for blocked := false; !blocked; {
		if err := pool.QueryRow(ctx, query, underTest).Scan(&blocked); err != nil {
			t.Fatalf("wait for the filter to be blocked by the other process: %v", err)
		}
	}
}

func TestCA9_ClaudeThatNeverAnswersIsUnavailable(t *testing.T) {
	pool := emptyDatabase(t)
	installClaude(t, "", hang)
	item := seedNote(t, pool, ingestedNote())
	client := llm.Client{Timeout: 200 * time.Millisecond}
	ctx := withLimit(t, stepLimit)

	status, err := filter.Process(ctx, pool, client, loadedProfiles(), item)

	// Running out of the limit of the test is also ErrUnavailable: it would hide a question without its own.
	if ctx.Err() != nil {
		t.Fatalf("Process() took the %v of the test, want it to end at the %v of the client", stepLimit, client.Timeout)
	}
	outcome{status, err}.requireError(t, llm.ErrUnavailable, llm.ErrNoAnswer)
	assertUntouched(t, pool, item)
}

func TestCA18_WaitingForClaudeHoldsNoConnection(t *testing.T) {
	pool := emptyDatabase(t)
	single := connect(t, map[string]string{"pool_max_conns": "1"})
	claude := installClaude(t, envelope(goodAnswer().json(t)), waitRelease, printOut)
	item := seedNote(t, pool, ingestedNote())
	done := start(t, single, item)
	claude.waitAsked(t, done)

	_, err := single.Exec(withLimit(t, stepLimit), "UPDATE content_items SET status = 'failed' WHERE id = $1", item)
	if err != nil {
		t.Fatalf("change the item with the only connection, while claude thinks, error = %v, want nil", err)
	}

	claude.release(t)
	waitOutcome(t, done).require(t, "failed")
}

// rival is what another process leaves in the item while claude thinks.
type rival struct {
	name  string
	state itemState
}

func (r rival) write(t *testing.T, tx pgx.Tx, itemID int64) {
	t.Helper()
	const query = "UPDATE content_items SET status = $2, status_reason = nullif($3, '') WHERE id = $1"
	if _, err := tx.Exec(t.Context(), query, itemID, r.state.Status, r.state.Reason); err != nil {
		t.Fatalf("change the item as another process: %v", err)
	}
	for _, judged := range r.state.Judgments {
		seedJudgment(t, tx, itemID, judged)
	}
}

func rivals() []rival {
	return []rival{
		{"moved without a judgment", itemState{Status: "failed", Reason: "voice provider timeout"}},
		{"judged", itemState{
			Status: "rejected", Reason: reasonLowScore, Judgments: []judgment{judgedAgo(time.Minute, 2).rejected()},
		}},
	}
}

func isolationLevels() map[string]string {
	return map[string]string{
		"read committed":  `-c default_transaction_isolation=read\ committed`,
		"repeatable read": `-c default_transaction_isolation=repeatable\ read`,
	}
}

// race lets the rival write while claude thinks, and commit before or after the filter starts to save.
func race(t *testing.T, options string, other rival, commitWhileSaving bool) {
	t.Helper()
	pool := emptyDatabase(t)
	filtering := connect(t, map[string]string{"application_name": underTest, "options": options})
	claude := installClaude(t, envelope(goodAnswer().json(t)), waitRelease, printOut)
	item := seedNote(t, pool, ingestedNote())
	done := start(t, filtering, item)
	claude.waitAsked(t, done)

	err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		other.write(t, tx, item)
		if commitWhileSaving {
			claude.release(t)
			waitBlocked(t, pool)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("commit as another process: %v", err)
	}
	claude.release(t)

	waitOutcome(t, done).require(t, other.state.Status)
	assertState(t, pool, item, other.state)
}

func TestCA19_TheFirstProcessToDecideWins(t *testing.T) {
	for level, options := range isolationLevels() {
		for _, other := range rivals() {
			t.Run(level+", "+other.name+" before the save", func(t *testing.T) {
				race(t, options, other, false)
			})
			t.Run(level+", "+other.name+" during the save", func(t *testing.T) {
				race(t, options, other, true)
			})
		}
	}
}
