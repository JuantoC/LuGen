package filter

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const coveredWindow = 14 * 24 * time.Hour

type article struct {
	profile     string
	title       string
	body        string
	publishedAt time.Time
}

func readItem(ctx context.Context, pool *pgxpool.Pool, itemID int64) (contentItem, error) {
	const query = `
SELECT status, EXISTS (SELECT FROM filter_results WHERE content_item_id = id) FROM content_items WHERE id = $1`
	var item contentItem
	err := pool.QueryRow(ctx, query, itemID).Scan(&item.status, &item.hasResult)
	if errors.Is(err, pgx.ErrNoRows) {
		return contentItem{}, fmt.Errorf("content item %d %w", itemID, ErrItemNotFound)
	}
	if err != nil {
		return contentItem{}, fmt.Errorf("read content item %d: %w", itemID, err)
	}
	return item, nil
}

func readArticle(ctx context.Context, pool *pgxpool.Pool, itemID int64) (article, error) {
	const query = "SELECT profile, title, body, published_at FROM articles WHERE content_item_id = $1"
	var note article
	err := pool.QueryRow(ctx, query, itemID).Scan(&note.profile, &note.title, &note.body, &note.publishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return article{}, fmt.Errorf("content item %d %w", itemID, ErrNoArticle)
	}
	if err != nil {
		return article{}, fmt.Errorf("read the article of content item %d: %w", itemID, err)
	}
	return note, nil
}

// acceptedTitles also checks the status: a person may discard an accepted item or send it back for a new judgment.
func acceptedTitles(ctx context.Context, pool *pgxpool.Pool, profile string, exceptItemID int64) ([]string, error) {
	const query = `
SELECT a.title
FROM filter_results r
JOIN content_items i ON i.id = r.content_item_id
JOIN articles a ON a.content_item_id = r.content_item_id
WHERE a.profile = $1 AND r.content_item_id <> $2 AND r.judged_at >= now() - $3::interval
	AND r.accepted AND i.status <> ALL ($4)
ORDER BY r.judged_at, r.content_item_id`
	notCovered := []string{statusIngested, statusRejected}
	// CollectRows also returns the error of Query.
	rows, _ := pool.Query(ctx, query, profile, exceptItemID, coveredWindow, notCovered)
	titles, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the accepted titles of profile %q: %w", profile, err)
	}
	return titles, nil
}

// save returns the status that another process left if it moved the item first.
func save(ctx context.Context, pool *pgxpool.Pool, itemID int64, decided decision) (string, error) {
	var status string
	// A stricter level, set in the database or its URL, would turn losing the race into a serialization error.
	options := pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
	err := pgx.BeginTxFunc(ctx, pool, options, func(tx pgx.Tx) error {
		var err error
		status, err = saveIfIngested(ctx, tx, itemID, decided)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("save the judgment of content item %d: %w", itemID, err)
	}
	return status, nil
}

func saveIfIngested(ctx context.Context, tx pgx.Tx, itemID int64, decided decision) (string, error) {
	const query = `
UPDATE content_items SET status = $3, status_reason = nullif($4, '') WHERE id = $1 AND status = $2`
	tag, err := tx.Exec(ctx, query, itemID, statusIngested, decided.status, decided.statusReason)
	if err != nil {
		return "", fmt.Errorf("change the status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return readStatus(ctx, tx, itemID)
	}
	return decided.status, saveResult(ctx, tx, itemID, decided)
}

func readStatus(ctx context.Context, tx pgx.Tx, itemID int64) (string, error) {
	var status string
	if err := tx.QueryRow(ctx, "SELECT status FROM content_items WHERE id = $1", itemID).Scan(&status); err != nil {
		return "", fmt.Errorf("read the status another process left: %w", err)
	}
	return status, nil
}

func saveResult(ctx context.Context, tx pgx.Tx, itemID int64, decided decision) error {
	const query = `
INSERT INTO filter_results (content_item_id, kind, score, repeats, reason, accepted, model, prompt_version, judged_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
ON CONFLICT (content_item_id) DO UPDATE SET
	kind = excluded.kind, score = excluded.score, repeats = excluded.repeats, reason = excluded.reason,
	accepted = excluded.accepted, model = excluded.model, prompt_version = excluded.prompt_version,
	judged_at = excluded.judged_at`
	_, err := tx.Exec(ctx, query,
		itemID, decided.kind, decided.score, decided.repeats, decided.reason, decided.isAccepted(), model, promptVersion)
	if err != nil {
		return fmt.Errorf("write the filter result: %w", err)
	}
	return nil
}
