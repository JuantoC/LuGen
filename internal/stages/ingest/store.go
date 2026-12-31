package ingest

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/JuantoC/LuGen/internal/core/profiles"
)

// profileLockClass goes in a lock of two keys, which never collides with those of one, such as that of the migrations.
const profileLockClass int32 = 1

// lockProfile goes in its own statement: the next one has to see what the run that held the lock committed.
func lockProfile(ctx context.Context, tx pgx.Tx, profile string) error {
	const query = "SELECT pg_advisory_xact_lock($1::int, hashtext($2::text))"
	if _, err := tx.Exec(ctx, query, profileLockClass, profile); err != nil {
		return fmt.Errorf("wait for other runs of the profile: %w", err)
	}
	return nil
}

func knownURLs(ctx context.Context, tx pgx.Tx, profile string, read []decidedArticle) (map[string]bool, error) {
	urls := make([]string, len(read))
	for i, a := range read {
		urls[i] = a.url
	}
	// The error of Query comes back in CollectRows.
	rows, _ := tx.Query(ctx, "SELECT url FROM articles WHERE profile = $1 AND url = ANY($2)", profile, urls)
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("find the known articles: %w", err)
	}
	known := make(map[string]bool, len(stored))
	for _, url := range stored {
		known[url] = true
	}
	return known, nil
}

type articleColumns struct {
	statuses, reasons, urls, titles, bodies []string
	publishedAt                             []time.Time
}

// insertArticles returns the ids of the items it leaves ingested, in ascending order.
func insertArticles(
	ctx context.Context, tx pgx.Tx, profile profiles.Profile, ingestedAt time.Time, articles []decidedArticle,
) ([]int64, error) {
	// MERGE because, unlike that of INSERT, its RETURNING can pair each new id with its article.
	const query = `
WITH item AS (
	MERGE INTO content_items
	USING unnest($4::text[], $5::text[], $6::text[], $7::text[], $8::text[], $9::timestamptz[])
		AS article (status, reason, url, title, body, published_at)
	ON false
	WHEN NOT MATCHED THEN INSERT (status, status_reason) VALUES (article.status, nullif(article.reason, ''))
	RETURNING content_items.id, content_items.status, article.url, article.title, article.body, article.published_at
), stored AS (
	INSERT INTO articles (content_item_id, profile, source, url, title, body, published_at, ingested_at)
	SELECT id, $1, $2, url, title, body, published_at, $3 FROM item
)
SELECT id FROM item WHERE status = $10 ORDER BY id`
	c := columnsOf(articles)
	// The error of Query comes back in CollectRows.
	rows, _ := tx.Query(ctx, query, profile.Name, profile.Source.Name, ingestedAt,
		c.statuses, c.reasons, c.urls, c.titles, c.bodies, c.publishedAt, statusIngested)
	ingestedIDs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("insert the articles: %w", err)
	}
	return ingestedIDs, nil
}

func columnsOf(articles []decidedArticle) articleColumns {
	var c articleColumns
	for _, a := range articles {
		c.statuses = append(c.statuses, a.outcome.status)
		c.reasons = append(c.reasons, a.outcome.reason)
		c.urls = append(c.urls, a.url)
		c.titles = append(c.titles, a.title)
		c.bodies = append(c.bodies, a.body)
		c.publishedAt = append(c.publishedAt, a.publishedAt)
	}
	return c
}
