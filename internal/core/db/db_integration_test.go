//go:build integration

package db_test

import (
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pressly/goose/v3"

	"github.com/JuantoC/LuGen/internal/core/db"
)

const defaultTestDatabaseURL = "postgresql://lugen:lugen@localhost:5432/lugen_test"

func testDatabaseURL() string {
	if u := os.Getenv("LUGEN_TEST_DATABASE_URL"); u != "" {
		return u
	}
	return defaultTestDatabaseURL
}

// refuseOtherDatabases protects every test here, not only the one that resets the schema: they all drop tables,
// and LUGEN_TEST_DATABASE_URL could point anywhere.
const refuseOtherDatabases = `
DO $$ BEGIN
	IF current_database() NOT LIKE 'lugen\_test%' THEN
		RAISE EXCEPTION 'refusing to run on %: its name does not start with lugen_test', current_database();
	END IF;
END $$`

func connect(t *testing.T) *pgxpool.Pool {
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
	return pool
}

func newMigrator(t *testing.T, pool *pgxpool.Pool) *goose.Provider {
	t.Helper()
	m, err := db.NewMigrator(pool)
	if err != nil {
		t.Fatalf("NewMigrator() error = %v", err)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Errorf("migrator Close() error = %v", err)
		}
	})
	return m
}

func migrateDownToZero(t *testing.T, m *goose.Provider) {
	t.Helper()
	if _, err := m.DownTo(t.Context(), 0); err != nil {
		t.Fatalf("DownTo(0) error = %v", err)
	}
}

func migrateUp(t *testing.T, m *goose.Provider) {
	t.Helper()
	if _, err := m.Up(t.Context()); err != nil {
		t.Fatalf("Up() error = %v", err)
	}
}

// cleanSchema connects to lugen_test and leaves it with every migration applied from scratch.
func cleanSchema(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := connect(t)
	m := newMigrator(t, pool)
	migrateDownToZero(t, m)
	migrateUp(t, m)
	return pool
}

func insertStatus(t *testing.T, pool *pgxpool.Pool, status string) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(t.Context(), "INSERT INTO content_items (status) VALUES ($1) RETURNING id", status).Scan(&id)
	if err != nil {
		t.Fatalf("insert status %q error = %v, want nil", status, err)
	}
	return id
}

func tableExists(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	var exists bool
	err := pool.QueryRow(t.Context(), "SELECT to_regclass('content_items') IS NOT NULL").Scan(&exists)
	if err != nil {
		t.Fatalf("query content_items existence: %v", err)
	}
	return exists
}

func countRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM content_items").Scan(&n); err != nil {
		t.Fatalf("count content_items: %v", err)
	}
	return n
}

func TestCA11_ContentItemsAcceptsEveryPlanStatus(t *testing.T) {
	planStatuses := []string{"ingested", "filtered", "scripted", "voiced", "rendered", "published", "rejected", "failed"}
	pool := cleanSchema(t)

	ids := map[int64]string{}
	for _, status := range planStatuses {
		id := insertStatus(t, pool, status)
		if prev, dup := ids[id]; dup {
			t.Errorf("insert status %q got id %d, already used by %q", status, id, prev)
		}
		ids[id] = status
	}
	if got, want := countRows(t, pool), len(planStatuses); got != want {
		t.Errorf("content_items rows = %d, want %d", got, want)
	}
}

func TestCA12_ContentItemsRejectsAnUnknownStatus(t *testing.T) {
	pool := cleanSchema(t)

	_, err := pool.Exec(t.Context(), "INSERT INTO content_items (status) VALUES ($1)", "pending")

	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		t.Fatalf("insert status %q error = %v, want a *pgconn.PgError", "pending", err)
	}
	if pgErr.Code != "23514" {
		t.Errorf("insert status %q SQLSTATE = %s, want 23514", "pending", pgErr.Code)
	}
	if pgErr.ConstraintName != "content_items_status_valid" {
		t.Errorf("insert status %q constraint = %q, want %q", "pending", pgErr.ConstraintName, "content_items_status_valid")
	}
	if got := countRows(t, pool); got != 0 {
		t.Errorf("content_items rows = %d, want 0", got)
	}
}

func TestCA13_ContentItemsRejectsANullStatus(t *testing.T) {
	pool := cleanSchema(t)

	_, err := pool.Exec(t.Context(), "INSERT INTO content_items (status) VALUES (NULL)")

	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		t.Fatalf("insert NULL status error = %v, want a *pgconn.PgError", err)
	}
	if pgErr.Code != "23502" {
		t.Errorf("insert NULL status SQLSTATE = %s, want 23502", pgErr.Code)
	}
}

func TestCA14_MigrationsGoDownAndUpAgain(t *testing.T) {
	pool := cleanSchema(t)
	insertStatus(t, pool, "ingested")
	m := newMigrator(t, pool)

	migrateDownToZero(t, m)
	if tableExists(t, pool) {
		t.Errorf("after DownTo(0) content_items exists, want it dropped")
	}

	migrateUp(t, m)
	if !tableExists(t, pool) {
		t.Fatalf("after Up() content_items does not exist, want it created")
	}
	if got := countRows(t, pool); got != 0 {
		t.Errorf("after Up() content_items rows = %d, want 0", got)
	}
}

func TestCA15_CheckSucceedsOnTheTestDatabase(t *testing.T) {
	pool, err := db.Connect(t.Context(), testDatabaseURL())
	if err != nil {
		t.Fatalf("Connect(test database) error = %v", err)
	}
	defer pool.Close()

	if err := db.Check(t.Context(), pool); err != nil {
		t.Errorf("Check(test database) error = %v, want nil", err)
	}
}

func TestCA15_CheckFailsWhenTheDatabaseDoesNotAnswer(t *testing.T) {
	pool, err := db.Connect(t.Context(), "postgresql://lugen:lugen@127.0.0.1:1/lugen")
	if err != nil {
		t.Fatalf("Connect(unreachable) error = %v, want a pool", err)
	}
	defer pool.Close()

	if err := db.Check(t.Context(), pool); err == nil {
		t.Errorf("Check(unreachable) error = nil, want an error")
	}
}

// muteDatabaseURL points at a local port that takes connections and never answers: the kernel completes the
// handshake, so nobody has to accept.
func muteDatabaseURL(t *testing.T) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on a mute port: %v", err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close the mute port: %v", err)
		}
	})
	return "postgresql://lugen:lugen@" + listener.Addr().String() + "/lugen"
}

func TestCA7_CheckGivesUpOnADatabaseThatNeverAnswers(t *testing.T) {
	// Longer than the deadline of Check, and never handed to it: without that deadline the test fails, not hangs.
	const limit = 10 * time.Second
	t.Setenv("PGCONNECT_TIMEOUT", "")
	pool, err := db.Connect(t.Context(), muteDatabaseURL(t))
	if err != nil {
		t.Fatalf("Connect(mute database) error = %v, want a pool", err)
	}
	t.Cleanup(pool.Close)

	result := make(chan error, 1)
	go func() { result <- db.Check(t.Context(), pool) }()

	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Check(mute database) error = %v, want context.DeadlineExceeded", err)
		}
	case <-time.After(limit):
		t.Fatalf("Check(mute database) did not return in %v, want context.DeadlineExceeded", limit)
	}
}
