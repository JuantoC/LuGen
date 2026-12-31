-- +goose Up
CREATE TABLE filter_results (
    content_item_id BIGINT PRIMARY KEY REFERENCES content_items (id) ON DELETE NO ACTION,
    kind TEXT NOT NULL,
    score INTEGER NOT NULL,
    repeats BOOLEAN NOT NULL,
    reason TEXT NOT NULL,
    accepted BOOLEAN NOT NULL,
    model TEXT NOT NULL,
    prompt_version INTEGER NOT NULL,
    judged_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT filter_results_kind_valid CHECK (
        kind IN (
            'discovery', 'exploration', 'technology', 'explainer', 'recap', 'announcement', 'administrative', 'other'
        )
    ),
    CONSTRAINT filter_results_score_valid CHECK (score BETWEEN 1 AND 5)
);

-- +goose Down
DROP TABLE filter_results;
