CREATE INDEX IF NOT EXISTS management_update_events_attempt_idx
    ON management_update_events (source, version, operation_id, occurred_at, id);
