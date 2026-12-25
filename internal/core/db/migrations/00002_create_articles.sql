-- +goose Up
CREATE TABLE articles (
    content_item_id BIGINT PRIMARY KEY REFERENCES content_items (id) ON DELETE NO ACTION,
    profile TEXT NOT NULL,
    source TEXT NOT NULL,
    url TEXT NOT NULL,
    title TEXT NOT NULL,
    body TEXT NOT NULL,
    published_at TIMESTAMPTZ NOT NULL,
    ingested_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT articles_profile_url_unique UNIQUE (profile, url)
);

ALTER TABLE content_items ADD COLUMN status_reason TEXT;

-- +goose Down
ALTER TABLE content_items DROP COLUMN status_reason;

DROP TABLE articles;
