-- Per-video models can charge a fixed base price plus metered reference video.
ALTER TABLE channel_pricing_intervals
    ADD COLUMN IF NOT EXISTS reference_video_per_second_price NUMERIC(20, 10)
    CHECK (reference_video_per_second_price >= 0);

ALTER TABLE channel_account_stats_pricing_intervals
    ADD COLUMN IF NOT EXISTS reference_video_per_second_price NUMERIC(20, 10)
    CHECK (reference_video_per_second_price >= 0);
