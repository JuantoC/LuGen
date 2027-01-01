package filter

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	coveredWindow = 14 * 24 * time.Hour
	// acceptanceLockClass goes in a lock of two keys, and is not the class that the ingestion uses for its profiles.
	acceptanceLockClass int32 = 2
)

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

type acceptedNote struct {
	ItemID int64
	Title  string
}

func titlesOf(notes []acceptedNote) []string {
	titles := make([]string, len(notes))
	for i, n := range notes {
		titles[i] = n.Title
	}
	return titles
}

// querier is the pool before the question, and the transaction that saves after it.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// acceptedNotes also checks the status: a person may discard an accepted item or send it back for a new judgment.
func acceptedNotes(ctx context.Context, from querier, profile string, exceptItemID int64) ([]acceptedNote, error) {
	const query = `
SELECT r.content_item_id, a.title
FROM filter_results r
JOIN content_items i ON i.id = r.content_item_id
JOIN articles a ON a.content_item_id = r.content_item_id
WHERE a.profile = $1 AND r.content_item_id <> $2 AND r.judged_at >= now() - $3::interval
	AND r.accepted AND i.status <> ALL ($4)
ORDER BY r.judged_at, r.content_item_id`
	notCovered := []string{statusIngested, statusRejected}
	// CollectRows also returns the error of Query.
	rows, _ := from.Query(ctx, query, profile, exceptItemID, coveredWindow, notCovered)
	notes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[acceptedNote])
	if err != nil {
		return nil, fmt.Errorf("read the accepted titles of profile %q: %w", profile, err)
	}
	return notes, nil
}

// readCommitted overrides a stricter level, set in the database or its URL, which would turn losing the race into a
// serialization error.
func readCommitted() pgx.TxOptions {
	return pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
}

// save returns the status that another process left if it moved the item first.
func save(ctx context.Context, pool *pgxpool.Pool, itemID int64, decided decision) (string, error) {
	var status string
	err := pgx.BeginTxFunc(ctx, pool, readCommitted(), func(tx pgx.Tx) error {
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
	// Before the item: two processes with the same one would wait for each other.
	if err := lockAcceptances(ctx, tx, decided); err != nil {
		return "", err
	}
	isMoved, err := moveIfIngested(ctx, tx, itemID, decided.status, decided.statusReason)
	if err != nil {
		return "", err
	}
	if !isMoved {
		return readStatus(ctx, tx, itemID)
	}
	if err := requireUpToDate(ctx, tx, itemID, decided); err != nil {
		return "", err
	}
	return decided.status, saveResult(ctx, tx, itemID, decided)
}

// lockAcceptances goes in its own statement: requireUpToDate has to see what the process that held the lock committed.
func lockAcceptances(ctx context.Context, tx pgx.Tx, decided decision) error {
	if !decided.isAccepted() {
		return nil
	}
	const query = "SELECT pg_advisory_xact_lock($1::int, hashtext($2::text))"
	if _, err := tx.Exec(ctx, query, acceptanceLockClass, decided.profile); err != nil {
		return fmt.Errorf("wait for the other notes of the profile: %w", err)
	}
	return nil
}

// requireUpToDate compares by item: another note may have the title of one that Claude did see.
func requireUpToDate(ctx context.Context, tx pgx.Tx, itemID int64, decided decision) error {
	if !decided.isAccepted() {
		return nil
	}
	current, err := acceptedNotes(ctx, tx, decided.profile, itemID)
	if err != nil {
		return err
	}
	isNew := func(n acceptedNote) bool {
		return !slices.ContainsFunc(decided.covered, func(seen acceptedNote) bool { return seen.ItemID == n.ItemID })
	}
	if slices.ContainsFunc(current, isNew) {
		return errAcceptedMeanwhile
	}
	return nil
}

// moveIfIngested tells whether it moved the item: another process may have done it first.
func moveIfIngested(ctx context.Context, tx pgx.Tx, itemID int64, status, reason string) (bool, error) {
	const query = `
UPDATE content_items SET status = $3, status_reason = nullif($4, '') WHERE id = $1 AND status = $2`
	tag, err := tx.Exec(ctx, query, itemID, statusIngested, status, reason)
	if err != nil {
		return false, fmt.Errorf("change the status: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// failIfIngested also deletes the judgment of an item that a person sent back: its title would still count as covered.
func failIfIngested(ctx context.Context, pool *pgxpool.Pool, itemID int64, reason string) (bool, error) {
	var isFailed bool
	err := pgx.BeginTxFunc(ctx, pool, readCommitted(), func(tx pgx.Tx) error {
		var err error
		isFailed, err = moveIfIngested(ctx, tx, itemID, statusFailed, reason)
		if err != nil || !isFailed {
			return err
		}
		return deleteResult(ctx, tx, itemID)
	})
	if err != nil {
		return false, fmt.Errorf("save content item %d as failed, %s: %w", itemID, reason, err)
	}
	return isFailed, nil
}

func deleteResult(ctx context.Context, tx pgx.Tx, itemID int64) error {
	if _, err := tx.Exec(ctx, "DELETE FROM filter_results WHERE content_item_id = $1", itemID); err != nil {
		return fmt.Errorf("delete the previous filter result: %w", err)
	}
	return nil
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
