CREATE UNLOGGED TABLE IF NOT EXISTS canvas_image_results (
    task_id TEXT PRIMARY KEY,
    expires_at TIMESTAMPTZ NOT NULL,
    result BYTEA,
    CHECK (octet_length(result) <= 67108864)
);

CREATE INDEX IF NOT EXISTS canvas_image_results_expiry_idx ON canvas_image_results (expires_at);
