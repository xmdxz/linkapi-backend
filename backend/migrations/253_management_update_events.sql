CREATE TABLE IF NOT EXISTS management_update_events (
    id varchar(255) PRIMARY KEY,
    source varchar(16) NOT NULL CHECK (source IN ('release', 'install', 'upstream')),
    version varchar(128) NOT NULL,
    operation_id varchar(255) NOT NULL,
    stage varchar(64) NOT NULL,
    status varchar(16) NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'warning', 'skipped')),
    message varchar(255) NOT NULL,
    url varchar(512) NOT NULL DEFAULT '',
    occurred_at timestamptz NOT NULL
);

CREATE INDEX IF NOT EXISTS management_update_events_recent_idx
    ON management_update_events (occurred_at DESC, id DESC);
