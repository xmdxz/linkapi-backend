ALTER TABLE canvas_image_results SET LOGGED;
ALTER TABLE canvas_image_results
    ADD COLUMN task JSONB,
    ADD COLUMN lease_until TIMESTAMPTZ,
    ADD COLUMN retain_until TIMESTAMPTZ;
