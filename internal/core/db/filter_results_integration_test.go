//go:build integration

package db_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pressly/goose/v3"
)

const (
	versionBeforeFilterResults = 2

	checkViolation = "23514"
)

func newFilterResult(itemID int64) pgx.NamedArgs {
	return pgx.NamedArgs{
		"content_item_id": itemID,
		"kind":            "discovery",
		"score":           4,
		"repeats":         false,
		"reason":          "Hay una historia clara.",
		"accepted":        true,
		"model":           "claude-sonnet-5-6",
		"prompt_version":  1,
		"judged_at":       time.Date(2026, time.December, 27, 6, 0, 0, 0, time.UTC),
	}
}

func saveFilterResult(t *testing.T, pool *pgxpool.Pool, columns pgx.NamedArgs) error {
	t.Helper()
	_, err := pool.Exec(t.Context(), `
		INSERT INTO filter_results (content_item_id, kind, score, repeats, reason, accepted, model, prompt_version, judged_at)
		VALUES (@content_item_id, @kind, @score, @repeats, @reason, @accepted, @model, @prompt_version, @judged_at)`, columns)
	return err
}

func mustSaveFilterResult(t *testing.T, pool *pgxpool.Pool, columns pgx.NamedArgs) {
	t.Helper()
	if err := saveFilterResult(t, pool, columns); err != nil {
		t.Fatalf("save the filter result %v error = %v, want nil", columns, err)
	}
}

func assertFilterResults(t *testing.T, pool *pgxpool.Pool, want int) {
	t.Helper()
	var got int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM filter_results").Scan(&got); err != nil {
		t.Fatalf("count filter_results: %v", err)
	}
	if got != want {
		t.Errorf("filter_results rows = %d, want %d", got, want)
	}
}

// requireRejection stops the test unless err is that SQLSTATE raised on filter_results.
func requireRejection(t *testing.T, what string, err error, code string) pgconn.PgError {
	t.Helper()
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		t.Fatalf("%s error = %v, want a *pgconn.PgError", what, err)
	}
	if pgErr.Code != code || pgErr.TableName != "filter_results" {
		t.Fatalf("%s error = %v on table %q, want SQLSTATE %s on filter_results", what, pgErr, pgErr.TableName, code)
	}
	return *pgErr
}

func migrateTo(t *testing.T, m *goose.Provider, version int64) {
	t.Helper()
	current, err := m.GetDBVersion(t.Context())
	if err != nil {
		t.Fatalf("GetDBVersion() error = %v", err)
	}
	move := m.UpTo
	if current > version {
		move = m.DownTo
	}
	if _, err := move(t.Context(), version); err != nil {
		t.Fatalf("migrate from version %d to %d error = %v, want nil", current, version, err)
	}
}

func assertItemsAndArticles(t *testing.T, pool *pgxpool.Pool, items []itemWithReason, articles []article) {
	t.Helper()
	if diff := cmp.Diff(items, itemsWithReason(t, pool)); diff != "" {
		t.Errorf("content_items mismatch (-want +got):\n%s", diff)
	}
	assertArticles(t, pool, articles...)
}

func TestCA26_FilterResultsMigrationKeepsItemsAndArticles(t *testing.T) {
	pool := emptyDatabase(t)
	m := newMigrator(t, pool)
	migrateTo(t, m, versionBeforeFilterResults)
	var articles []article
	for _, status := range []string{
		"ingested", "filtered", "scripted", "voiced", "rendered", "published", "rejected", "failed",
	} {
		saved := newArticle(insertStatus(t, pool, status))
		saved.URL += status
		mustSaveArticle(t, pool, saved)
		articles = append(articles, saved)
	}
	if _, err := pool.Exec(t.Context(),
		"UPDATE content_items SET status_reason = 'text too short' WHERE status = 'rejected'"); err != nil {
		t.Fatalf("give a reason to the rejected item: %v", err)
	}
	items := itemsWithReason(t, pool)

	migrateUp(t, m)

	assertFilterResults(t, pool, 0)
	assertItemsAndArticles(t, pool, items, articles)

	mustSaveFilterResult(t, pool, newFilterResult(items[1].ID))
	migrateTo(t, m, versionBeforeFilterResults)

	assertRelations(t, pool, "after going down", false, "filter_results")
	assertItemsAndArticles(t, pool, items, articles)

	migrateUp(t, m)

	assertFilterResults(t, pool, 0)
	assertItemsAndArticles(t, pool, items, articles)
}

func TestCA27_FilterResultsRejectsValuesOutsideItsLists(t *testing.T) {
	pool := cleanSchema(t)
	item := insertStatus(t, pool, "filtered")
	for _, tc := range []struct {
		name, column string
		value        any
		constraint   string
	}{
		{"score 0", "score", 0, "filter_results_score_valid"},
		{"score 6", "score", 6, "filter_results_score_valid"},
		{"unknown kind", "kind", "gossip", "filter_results_kind_valid"},
		{"empty kind", "kind", "", "filter_results_kind_valid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			columns := newFilterResult(item)
			columns[tc.column] = tc.value

			pgErr := requireRejection(t, "save "+tc.name, saveFilterResult(t, pool, columns), checkViolation)

			if pgErr.ConstraintName != tc.constraint {
				t.Errorf("save %s constraint = %q, want %q", tc.name, pgErr.ConstraintName, tc.constraint)
			}
			assertFilterResults(t, pool, 0)
		})
	}
}

func TestCA27_FilterResultsRejectsAMissingValue(t *testing.T) {
	pool := cleanSchema(t)
	item := insertStatus(t, pool, "filtered")
	for column := range newFilterResult(item) {
		t.Run(column, func(t *testing.T) {
			columns := newFilterResult(item)
			columns[column] = nil

			pgErr := requireRejection(t, "save without "+column, saveFilterResult(t, pool, columns), notNullViolation)

			if pgErr.ColumnName != column {
				t.Errorf("save without %s rejected column = %q, want %q", column, pgErr.ColumnName, column)
			}
			assertFilterResults(t, pool, 0)
		})
	}
}

func TestCA27_AnItemHasOneFilterResultAndCannotBeDeletedWithIt(t *testing.T) {
	pool := cleanSchema(t)
	item := insertStatus(t, pool, "filtered")
	mustSaveFilterResult(t, pool, newFilterResult(item))

	requireRejection(t, "save a second result", saveFilterResult(t, pool, newFilterResult(item)), uniqueViolation)
	requireRejection(t, "save a result of a missing item",
		saveFilterResult(t, pool, newFilterResult(item+1)), foreignKeyViolation)
	_, err := pool.Exec(t.Context(), "DELETE FROM content_items WHERE id = $1", item)
	requireRejection(t, "delete an item with a result", err, foreignKeyViolation)

	assertFilterResults(t, pool, 1)
}
