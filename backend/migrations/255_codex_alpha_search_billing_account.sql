ALTER TABLE accounts ADD CONSTRAINT accounts_codex_alpha_search_billing_check CHECK (
    extra->'codex_alpha_search_billing' IS DISTINCT FROM 'true'::jsonb OR
    (platform = 'local_web_search' AND type = 'internal' AND status = 'disabled' AND NOT schedulable
     AND deleted_at IS NULL AND credentials = '{}'::jsonb AND proxy_id IS NULL)
);

CREATE UNIQUE INDEX accounts_codex_alpha_search_billing_unique
    ON accounts ((extra->'codex_alpha_search_billing')) WHERE extra->'codex_alpha_search_billing' = 'true'::jsonb;

INSERT INTO accounts (name, platform, type, status, schedulable, concurrency, extra)
VALUES ('Codex Web Search (billing only)', 'local_web_search', 'internal', 'disabled', false, 1,
        '{"codex_alpha_search_billing":true}'::jsonb);
