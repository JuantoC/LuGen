-- +goose Up
CREATE TABLE content_items (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    status VARCHAR NOT NULL,
    CONSTRAINT content_items_status_valid CHECK (
        status IN ('ingested', 'filtered', 'scripted', 'voiced', 'rendered', 'published', 'rejected', 'failed')
    )
);

-- +goose Down
DROP TABLE content_items;
