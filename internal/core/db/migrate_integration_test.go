//go:build integration

package db_test

import (
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/core/db"
)

type riverMigration struct {
	Line      string
	Version   int64
	CreatedAt time.Time
}

type contentItem struct {
	ID     int64
	Status string
}

// emptyDatabase connects to lugen_test and leaves it with no table at all: no goose and no River migration applied.
func emptyDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := connect(t)
	if _, err := pool.Exec(t.Context(), "DROP SCHEMA public CASCADE; CREATE SCHEMA public"); err != nil {
		t.Fatalf("reset lugen_test schema error = %v", err)
	}
	return pool
}

func testLogger(t *testing.T) *slog.Logger {
	t.Helper()
	return slog.New(slog.NewTextHandler(t.Output(), nil))
}

func migrate(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if err := db.Migrate(t.Context(), pool, testLogger(t)); err != nil {
		t.Fatalf("Migrate() error = %v, want nil", err)
	}
}

func relationExists(t *testing.T, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	var exists bool
	if err := pool.QueryRow(t.Context(), "SELECT to_regclass($1) IS NOT NULL", name).Scan(&exists); err != nil {
		t.Fatalf("query %s existence: %v", name, err)
	}
	return exists
}

func gooseVersion(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	version, err := newMigrator(t, pool).GetDBVersion(t.Context())
	if err != nil {
		t.Fatalf("goose GetDBVersion() error = %v", err)
	}
	return version
}

func riverMigrations(t *testing.T, pool *pgxpool.Pool) []riverMigration {
	t.Helper()
	rows, err := pool.Query(t.Context(), "SELECT line, version, created_at FROM river_migration ORDER BY line, version")
	if err != nil {
		t.Fatalf("query river_migration: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[riverMigration])
	if err != nil {
		t.Fatalf("read river_migration: %v", err)
	}
	return got
}

func contentItems(t *testing.T, pool *pgxpool.Pool) []contentItem {
	t.Helper()
	rows, err := pool.Query(t.Context(), "SELECT id, status FROM content_items ORDER BY id")
	if err != nil {
		t.Fatalf("query content_items: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[contentItem])
	if err != nil {
		t.Fatalf("read content_items: %v", err)
	}
	return got
}

// assertRelations fails the test unless every relation in names exists (want true) or none does (want false).
func assertRelations(t *testing.T, pool *pgxpool.Pool, when string, want bool, names ...string) {
	t.Helper()
	for _, name := range names {
		if got := relationExists(t, pool, name); got != want {
			t.Errorf("%s %s exists = %t, want %t", when, name, got, want)
		}
	}
}

// assertStatusRejected fails the test unless inserting status breaks the CHECK of content_items states.
func assertStatusRejected(t *testing.T, pool *pgxpool.Pool, status string) {
	t.Helper()
	_, err := pool.Exec(t.Context(), "INSERT INTO content_items (status) VALUES ($1)", status)
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		t.Fatalf("insert status %q error = %v, want a *pgconn.PgError", status, err)
	}
	if pgErr.ConstraintName != "content_items_status_valid" {
		t.Errorf("insert status %q constraint = %q, want %q", status, pgErr.ConstraintName, "content_items_status_valid")
	}
}

// firstMigration migrates an empty database and returns the goose version and the River versions it recorded.
func firstMigration(t *testing.T, pool *pgxpool.Pool) (int64, []riverMigration) {
	t.Helper()
	migrate(t, pool)
	gooseV, river := gooseVersion(t, pool), riverMigrations(t, pool)
	if gooseV == 0 {
		t.Fatalf("after the first Migrate() goose version = 0, want the embedded migrations applied")
	}
	if len(river) == 0 {
		t.Fatalf("after the first Migrate() river_migration is empty, want the River versions recorded")
	}
	return gooseV, river
}

func TestCA2_MigrateCreatesContentItemsAndTheRiverTables(t *testing.T) {
	pool := emptyDatabase(t)
	tables := []string{"content_items", "river_job", "river_migration"}
	assertRelations(t, pool, "before Migrate()", false, tables...)
	if t.Failed() {
		t.FailNow()
	}

	migrate(t, pool)

	assertRelations(t, pool, "after Migrate()", true, tables...)
	insertStatus(t, pool, "ingested")
	assertStatusRejected(t, pool, "pending")
}

func TestCA3_MigrateTwiceLeavesTheVersionsUnchanged(t *testing.T) {
	pool := emptyDatabase(t)
	wantGoose, wantRiver := firstMigration(t, pool)

	if err := db.Migrate(t.Context(), pool, testLogger(t)); err != nil {
		t.Fatalf("second Migrate() error = %v, want nil", err)
	}

	if got := gooseVersion(t, pool); got != wantGoose {
		t.Errorf("after the second Migrate() goose version = %d, want %d", got, wantGoose)
	}
	if diff := cmp.Diff(wantRiver, riverMigrations(t, pool)); diff != "" {
		t.Errorf("after the second Migrate() river_migration mismatch (-want +got):\n%s", diff)
	}
}

func TestCA4_MigrateAgainKeepsTheContentItems(t *testing.T) {
	pool := emptyDatabase(t)
	migrate(t, pool)
	for _, status := range []string{"ingested", "scripted", "published", "failed"} {
		insertStatus(t, pool, status)
	}
	want := contentItems(t, pool)

	if err := db.Migrate(t.Context(), pool, testLogger(t)); err != nil {
		t.Fatalf("second Migrate() error = %v, want nil", err)
	}

	if diff := cmp.Diff(want, contentItems(t, pool)); diff != "" {
		t.Errorf("after the second Migrate() content_items mismatch (-want +got):\n%s", diff)
	}
}
