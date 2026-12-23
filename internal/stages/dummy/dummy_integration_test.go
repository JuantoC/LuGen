//go:build integration

package dummy_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/core/db"
	"github.com/JuantoC/LuGen/internal/stages/dummy"
)

const (
	defaultTestDatabaseURL = "postgresql://lugen:lugen@localhost:5432/lugen_test"
	// stepLimit bounds every wait of these tests: a step that never happens fails the test instead of hanging it.
	stepLimit = 10 * time.Second
)

// refuseOtherDatabases protects whatever LUGEN_TEST_DATABASE_URL points at: these tests migrate and write.
const refuseOtherDatabases = `
DO $$ BEGIN
	IF current_database() NOT LIKE 'lugen\_test%' THEN
		RAISE EXCEPTION 'refusing to run on %: its name does not start with lugen_test', current_database();
	END IF;
END $$`

type outcome struct {
	status string
	err    error
}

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

// migratedDatabase connects to lugen_test with every migration applied.
func migratedDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := db.Connect(t.Context(), testDatabaseURL())
	if err != nil {
		t.Fatalf("Connect(test database) error = %v", err)
	}
	t.Cleanup(pool.Close)
	if err := db.Check(t.Context(), pool); err != nil {
		t.Fatalf("Check(test database) error = %v, want nil: is lugen_test up?", err)
	}
	if _, err := pool.Exec(t.Context(), refuseOtherDatabases); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(t.Context(), pool, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("Migrate(test database) error = %v", err)
	}
	return pool
}

func insertIngested(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(t.Context(), "INSERT INTO content_items (status) VALUES ('ingested') RETURNING id").Scan(&id)
	if err != nil {
		t.Fatalf("insert an ingested item: %v", err)
	}
	return id
}

// begin opens a transaction that never outlives the test.
func begin(t *testing.T, pool *pgxpool.Pool) pgx.Tx { //nolint:ireturn // pgx only hands out transactions as this interface
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(context.WithoutCancel(t.Context())); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Logf("roll back at the end of the test: %v", err)
		}
	})
	return tx
}

func execSQL(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(withLimit(t, stepLimit), sql, args...); err != nil {
		t.Fatalf("exec %q error = %v", sql, err)
	}
}

func commit(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(withLimit(t, stepLimit)); err != nil {
		t.Fatalf("commit the transaction of the caller error = %v, want nil", err)
	}
}

func rollback(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Rollback(withLimit(t, stepLimit)); err != nil {
		t.Fatalf("roll back the transaction of the caller error = %v, want nil", err)
	}
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func assertStatus(t *testing.T, q querier, when string, id int64, want string) {
	t.Helper()
	var got string
	err := q.QueryRow(withLimit(t, stepLimit), "SELECT status FROM content_items WHERE id = $1", id).Scan(&got)
	if err != nil {
		t.Fatalf("%s read the status of item %d: %v", when, id, err)
	}
	if got != want {
		t.Errorf("%s status of item %d = %q, want %q", when, id, got, want)
	}
}

func assertFiltered(t *testing.T, which string, got outcome) {
	t.Helper()
	if got.err != nil || got.status != "filtered" {
		t.Fatalf("%s Process() = %q, %v, want \"filtered\", nil", which, got.status, got.err)
	}
}

// startProcess runs Process in the background; the test does not end before it does.
func startProcess(ctx context.Context, t *testing.T, tx pgx.Tx, id int64) <-chan outcome {
	t.Helper()
	result := make(chan outcome, 1)
	var running sync.WaitGroup
	running.Go(func() {
		status, err := dummy.Process(ctx, tx, id)
		result <- outcome{status, err}
	})
	t.Cleanup(running.Wait)
	return result
}

// startBlockedProcess returns once Process is waiting for a lock of another session.
func startBlockedProcess(t *testing.T, pool *pgxpool.Pool, tx pgx.Tx, id int64) <-chan outcome {
	t.Helper()
	const query = "SELECT cardinality(pg_blocking_pids($1::int4)) > 0 FROM pg_sleep(0.02)"
	pid := tx.Conn().PgConn().PID()
	ctx := withLimit(t, stepLimit)
	result := startProcess(ctx, t, tx, id)
	for blocked := false; !blocked; {
		if err := pool.QueryRow(ctx, query, pid).Scan(&blocked); err != nil {
			t.Fatalf("wait until Process() is blocked: %v", err)
		}
		if len(result) > 0 {
			got := <-result
			t.Fatalf("Process() = %q, %v before the other transaction ended, want it to wait", got.status, got.err)
		}
	}
	return result
}

func TestCA11_ProcessGivesUpOnALockedItemAtTheDeadline(t *testing.T) {
	// Enough for a Process that does not have to wait: only the lock can make it run out of time.
	const patience = time.Second
	pool := migratedDatabase(t)
	id := insertIngested(t, pool)
	holder, worker := begin(t, pool), begin(t, pool)
	execSQL(t, holder, "SELECT id FROM content_items WHERE id = $1 FOR UPDATE", id)

	result := startProcess(withLimit(t, patience), t, worker, id)

	select {
	case got := <-result:
		if !errors.Is(got.err, context.DeadlineExceeded) {
			t.Errorf("Process() on a locked item error = %v, want context.DeadlineExceeded", got.err)
		}
	case <-time.After(stepLimit):
		// Releases the lock, so that Process ends and the test can too.
		rollback(t, holder)
		t.Fatalf("Process() with a deadline of %v did not return in %v while the item was locked", patience, stepLimit)
	}
	rollback(t, holder)
	assertStatus(t, pool, "after the deadline,", id, "ingested")
}

func TestCA13_ProcessLeavesTheTransactionToItsCaller(t *testing.T) {
	pool := migratedDatabase(t)
	id := insertIngested(t, pool)
	tx := begin(t, pool)

	status, err := dummy.Process(withLimit(t, stepLimit), tx, id)

	assertFiltered(t, "uncommitted", outcome{status, err})
	assertStatus(t, tx, "inside the transaction,", id, "filtered")
	assertStatus(t, pool, "from another session before the commit,", id, "ingested")
	rollback(t, tx)
	assertStatus(t, pool, "after the rollback,", id, "ingested")
}

func TestCA14_TwoTransactionsProcessTheSameItemAtOnce(t *testing.T) {
	pool := migratedDatabase(t)
	id := insertIngested(t, pool)
	first, second := begin(t, pool), begin(t, pool)

	status, err := dummy.Process(withLimit(t, stepLimit), first, id)
	assertFiltered(t, "first", outcome{status, err})
	result := startBlockedProcess(t, pool, second, id)
	commit(t, first)

	assertFiltered(t, "second", <-result)
	commit(t, second)
	assertStatus(t, pool, "after both commits,", id, "filtered")
}

func TestCA15_ProcessRespectsAStatusChangedWhileItWaited(t *testing.T) {
	pool := migratedDatabase(t)
	id := insertIngested(t, pool)
	other, worker := begin(t, pool), begin(t, pool)
	execSQL(t, other, "UPDATE content_items SET status = 'published' WHERE id = $1", id)

	result := startBlockedProcess(t, pool, worker, id)
	commit(t, other)

	if got := <-result; !errors.Is(got.err, dummy.ErrStatusNotProcessed) {
		t.Errorf("Process() on an item published meanwhile = %q, %v, want ErrStatusNotProcessed", got.status, got.err)
	}
	// Committing shows any change that Process made before returning the error.
	commit(t, worker)
	assertStatus(t, pool, "after the commit,", id, "published")
}
