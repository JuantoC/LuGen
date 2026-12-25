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
	versionBeforeArticles = 1

	uniqueViolation     = "23505"
	foreignKeyViolation = "23503"
	notNullViolation    = "23502"
)

type article struct {
	ContentItemID int64
	Profile       string
	Source        string
	URL           string
	Title         string
	Body          string
	PublishedAt   time.Time
	IngestedAt    time.Time
}

type itemWithReason struct {
	ID     int64
	Status string
	Reason *string
}

func newArticle(itemID int64) article {
	return article{
		ContentItemID: itemID,
		Profile:       "astro-es",
		Source:        "NASA",
		URL:           "https://example.com/news/webb/",
		Title:         "Webb looks at a star",
		Body:          "The telescope looked at a star.",
		PublishedAt:   time.Date(2026, time.December, 18, 10, 30, 0, 0, time.FixedZone("EST", -5*60*60)),
		IngestedAt:    time.Date(2026, time.December, 19, 6, 0, 0, 0, time.UTC),
	}
}

func (a article) columns() pgx.NamedArgs {
	return pgx.NamedArgs{
		"content_item_id": a.ContentItemID,
		"profile":         a.Profile,
		"source":          a.Source,
		"url":             a.URL,
		"title":           a.Title,
		"body":            a.Body,
		"published_at":    a.PublishedAt,
		"ingested_at":     a.IngestedAt,
	}
}

func saveArticle(t *testing.T, pool *pgxpool.Pool, columns pgx.NamedArgs) error {
	t.Helper()
	_, err := pool.Exec(t.Context(), `
		INSERT INTO articles (content_item_id, profile, source, url, title, body, published_at, ingested_at)
		VALUES (@content_item_id, @profile, @source, @url, @title, @body, @published_at, @ingested_at)`, columns)
	return err
}

func mustSaveArticle(t *testing.T, pool *pgxpool.Pool, a article) {
	t.Helper()
	if err := saveArticle(t, pool, a.columns()); err != nil {
		t.Fatalf("save article %q of profile %q error = %v, want nil", a.URL, a.Profile, err)
	}
}

func assertArticles(t *testing.T, pool *pgxpool.Pool, want ...article) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		SELECT content_item_id, profile, source, url, title, body, published_at, ingested_at
		FROM articles ORDER BY content_item_id`)
	if err != nil {
		t.Fatalf("query articles: %v", err)
	}
	got, err := pgx.AppendRows([]article(nil), rows, pgx.RowToStructByPos[article])
	if err != nil {
		t.Fatalf("read articles: %v", err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("articles mismatch (-want +got):\n%s", diff)
	}
}

func itemsWithReason(t *testing.T, pool *pgxpool.Pool) []itemWithReason {
	t.Helper()
	rows, err := pool.Query(t.Context(), "SELECT id, status, status_reason FROM content_items ORDER BY id")
	if err != nil {
		t.Fatalf("query content_items: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[itemWithReason])
	if err != nil {
		t.Fatalf("read content_items with their reason: %v", err)
	}
	return got
}

// requireViolation stops the test unless err is the given SQLSTATE raised on articles.
func requireViolation(t *testing.T, what string, err error, code string) pgconn.PgError {
	t.Helper()
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		t.Fatalf("%s error = %v, want a *pgconn.PgError", what, err)
	}
	if pgErr.Code != code || pgErr.TableName != "articles" {
		t.Fatalf("%s error = %v on table %q, want SQLSTATE %s on articles", what, pgErr, pgErr.TableName, code)
	}
	return *pgErr
}

func assertReasonColumn(t *testing.T, pool *pgxpool.Pool, when string, want bool) {
	t.Helper()
	var got bool
	err := pool.QueryRow(t.Context(), `SELECT EXISTS (
		SELECT FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'content_items' AND column_name = 'status_reason')`).Scan(&got)
	if err != nil {
		t.Fatalf("query status_reason existence: %v", err)
	}
	if got != want {
		t.Errorf("%s content_items.status_reason exists = %t, want %t", when, got, want)
	}
}

func migrateDownToBeforeArticles(t *testing.T, m *goose.Provider) {
	t.Helper()
	if _, err := m.DownTo(t.Context(), versionBeforeArticles); err != nil {
		t.Fatalf("DownTo(%d) error = %v, want nil", versionBeforeArticles, err)
	}
}

func TestCA2_PendingMigrationsKeepTheItemsOfThePreviousVersion(t *testing.T) {
	pool := emptyDatabase(t)
	m := newMigrator(t, pool)
	if _, err := m.UpTo(t.Context(), versionBeforeArticles); err != nil {
		t.Fatalf("UpTo(%d) error = %v", versionBeforeArticles, err)
	}
	var want []itemWithReason
	for _, status := range []string{
		"ingested", "filtered", "scripted", "voiced", "rendered", "published", "rejected", "failed",
	} {
		want = append(want, itemWithReason{ID: insertStatus(t, pool, status), Status: status})
	}

	migrateUp(t, m)

	assertRelations(t, pool, "after Up()", true, "articles")
	if diff := cmp.Diff(want, itemsWithReason(t, pool)); diff != "" {
		t.Errorf("after Up() content_items mismatch (-want +got):\n%s", diff)
	}
}

func TestCA3_ArticlesRejectsARepeatedURLInTheSameProfile(t *testing.T) {
	pool := cleanSchema(t)
	first := newArticle(insertStatus(t, pool, "ingested"))
	mustSaveArticle(t, pool, first)
	second := newArticle(insertStatus(t, pool, "ingested"))
	second.Source = "ESA"
	second.Title = "Corrected title"
	second.Body = "Corrected text."
	second.PublishedAt = first.PublishedAt.Add(time.Hour)
	second.IngestedAt = first.IngestedAt.Add(time.Hour)

	pgErr := requireViolation(t, "save the repeated URL", saveArticle(t, pool, second.columns()), uniqueViolation)

	if pgErr.ConstraintName != "articles_profile_url_unique" {
		t.Errorf("save the repeated URL constraint = %q, want %q", pgErr.ConstraintName, "articles_profile_url_unique")
	}
	assertArticles(t, pool, first)
}

func TestCA4_ArticlesAcceptsTheSameURLInTwoProfiles(t *testing.T) {
	pool := cleanSchema(t)
	spanish := newArticle(insertStatus(t, pool, "ingested"))
	english := newArticle(insertStatus(t, pool, "ingested"))
	english.Profile = "astro-en"
	english.Source = "NASA News"

	mustSaveArticle(t, pool, spanish)
	mustSaveArticle(t, pool, english)

	assertArticles(t, pool, spanish, english)
}

func TestCA5_ArticlesRejectsASecondArticleForTheSameItem(t *testing.T) {
	pool := cleanSchema(t)
	first := newArticle(insertStatus(t, pool, "ingested"))
	mustSaveArticle(t, pool, first)
	second := newArticle(first.ContentItemID)
	second.Profile = "astro-en"
	second.URL = "https://example.com/news/hubble/"

	requireViolation(t, "save a second article for the item", saveArticle(t, pool, second.columns()), uniqueViolation)

	assertArticles(t, pool, first)
}

func TestCA6_ArticlesRejectsAMissingItem(t *testing.T) {
	pool := cleanSchema(t)
	missing := insertStatus(t, pool, "ingested") + 1

	requireViolation(t, "save an article of a missing item", saveArticle(t, pool, newArticle(missing).columns()), foreignKeyViolation)

	assertArticles(t, pool)
}

func TestCA7_AnItemWithAnArticleCannotBeDeleted(t *testing.T) {
	pool := cleanSchema(t)
	saved := newArticle(insertStatus(t, pool, "rejected"))
	mustSaveArticle(t, pool, saved)

	_, err := pool.Exec(t.Context(), "DELETE FROM content_items WHERE id = $1", saved.ContentItemID)

	requireViolation(t, "delete an item with an article", err, foreignKeyViolation)
	if diff := cmp.Diff([]contentItem{{ID: saved.ContentItemID, Status: "rejected"}}, contentItems(t, pool)); diff != "" {
		t.Errorf("content_items mismatch (-want +got):\n%s", diff)
	}
	assertArticles(t, pool, saved)
}

func TestCA8_ArticlesRejectsAMissingValue(t *testing.T) {
	pool := cleanSchema(t)
	complete := newArticle(insertStatus(t, pool, "ingested"))
	for _, column := range []string{
		"content_item_id", "profile", "source", "url", "title", "body", "published_at", "ingested_at",
	} {
		t.Run(column, func(t *testing.T) {
			columns := complete.columns()
			columns[column] = nil

			pgErr := requireViolation(t, "save an article without "+column, saveArticle(t, pool, columns), notNullViolation)

			if pgErr.ColumnName != column {
				t.Errorf("save an article without %s rejected column = %q, want %q", column, pgErr.ColumnName, column)
			}
			assertArticles(t, pool)
		})
	}
}

func TestCA9_ItemsKeepTheReasonOfTheirStatus(t *testing.T) {
	pool := cleanSchema(t)
	want := []itemWithReason{
		{ID: insertStatus(t, pool, "ingested"), Status: "rejected", Reason: new("text too short")},
		{ID: insertStatus(t, pool, "ingested"), Status: "failed", Reason: new("voice provider timeout")},
	}

	for _, item := range want {
		_, err := pool.Exec(t.Context(),
			"UPDATE content_items SET status = $2, status_reason = $3 WHERE id = $1", item.ID, item.Status, item.Reason)
		if err != nil {
			t.Fatalf("save item as %s with a reason error = %v, want nil", item.Status, err)
		}
	}

	if diff := cmp.Diff(want, itemsWithReason(t, pool)); diff != "" {
		t.Errorf("content_items mismatch (-want +got):\n%s", diff)
	}
}

func TestCA10_ArticlesMigrationGoesDownAndUpAgainWithRows(t *testing.T) {
	pool := cleanSchema(t)
	m := newMigrator(t, pool)
	mustSaveArticle(t, pool, newArticle(insertStatus(t, pool, "ingested")))
	if _, err := pool.Exec(t.Context(),
		"INSERT INTO content_items (status, status_reason) VALUES ('rejected', 'text too short')"); err != nil {
		t.Fatalf("insert a rejected item with a reason error = %v, want nil", err)
	}
	want := contentItems(t, pool)

	migrateDownToBeforeArticles(t, m)

	assertRelations(t, pool, "after going down", false, "articles")
	assertReasonColumn(t, pool, "after going down", false)
	if diff := cmp.Diff(want, contentItems(t, pool)); diff != "" {
		t.Errorf("after going down content_items mismatch (-want +got):\n%s", diff)
	}

	migrateUp(t, m)

	assertRelations(t, pool, "after going up again", true, "articles")
	assertReasonColumn(t, pool, "after going up again", true)
	if diff := cmp.Diff(want, contentItems(t, pool)); diff != "" {
		t.Errorf("after going up again content_items mismatch (-want +got):\n%s", diff)
	}
}
