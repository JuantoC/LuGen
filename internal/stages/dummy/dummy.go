// Package dummy is a trial stage that moves a content item from ingested to filtered.
package dummy

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const (
	statusIngested = "ingested"
	statusFiltered = "filtered"
)

var (
	ErrItemNotFound       = errors.New("not found")
	ErrStatusNotProcessed = errors.New("dummy processes ingested")
)

// Process returns the status the item ends in. The caller owns tx: it commits or rolls back.
func Process(ctx context.Context, tx pgx.Tx, itemID int64) (string, error) {
	const query = "UPDATE content_items SET status = $3 WHERE id = $1 AND status = $2"
	tag, err := tx.Exec(ctx, query, itemID, statusIngested, statusFiltered)
	if err != nil {
		return "", fmt.Errorf("filter content item %d: %w", itemID, err)
	}
	if tag.RowsAffected() == 0 {
		return requireFiltered(ctx, tx, itemID)
	}
	return statusFiltered, nil
}

func requireFiltered(ctx context.Context, tx pgx.Tx, itemID int64) (string, error) {
	var status string
	err := tx.QueryRow(ctx, "SELECT status FROM content_items WHERE id = $1", itemID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("content item %d %w", itemID, ErrItemNotFound)
	}
	if err != nil {
		return "", fmt.Errorf("read status of content item %d: %w", itemID, err)
	}
	if status != statusFiltered {
		return "", fmt.Errorf("content item %d is %s, %w", itemID, status, ErrStatusNotProcessed)
	}
	return status, nil
}
