CREATE TABLE IF NOT EXISTS channel_model_pricing_notices (
    id BIGSERIAL PRIMARY KEY,
    email TEXT NOT NULL,
    channel_name TEXT NOT NULL,
    pricing JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_attempt_at TIMESTAMPTZ,
    sent_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS channel_model_pricing_notices_pending_idx
    ON channel_model_pricing_notices (last_attempt_at NULLS FIRST, id) WHERE sent_at IS NULL;
