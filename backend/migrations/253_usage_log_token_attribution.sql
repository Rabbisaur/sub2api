-- A NULL marks a pre-contract event. Set the default only for future writes.
ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS attribution JSONB;
ALTER TABLE usage_logs ALTER COLUMN attribution SET DEFAULT
    '{"v":1,"state":"unavailable","reason":"writer_unspecified"}'::jsonb;
