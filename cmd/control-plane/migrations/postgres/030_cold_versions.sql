-- QubeSight cold tier (030): version tracking of locked files. In a locked bucket the original version cannot be deleted, but someone with access can hide the file with a
-- "delete marker" or write a new version over it; ClickHouse always reads the latest version. The product records the version it wrote itself,
-- finds the difference in the maintenance round, restores the original version and raises an alarm. It only adds.

ALTER TABLE cold_days ADD COLUMN IF NOT EXISTS data_version TEXT NOT NULL DEFAULT '';          -- the (original) version the product wrote
ALTER TABLE cold_days ADD COLUMN IF NOT EXISTS data_read_version TEXT NOT NULL DEFAULT '';     -- the last version that must be read (the original or its restored copy)
ALTER TABLE cold_days ADD COLUMN IF NOT EXISTS manifest_version TEXT NOT NULL DEFAULT '';
ALTER TABLE cold_days ADD COLUMN IF NOT EXISTS manifest_read_version TEXT NOT NULL DEFAULT '';
ALTER TABLE cold_blocks ADD COLUMN IF NOT EXISTS digest_checked_at TIMESTAMPTZ;               -- the digest of the block files was re-verified before merging

CREATE TABLE IF NOT EXISTS cold_store_events (
    id BIGSERIAL PRIMARY KEY,
    at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    object_key TEXT NOT NULL,
    kind VARCHAR(16) NOT NULL,          -- hidden (delete marker) | overwritten (a new version on top) | changed (the block file's digest does not match)
    detail TEXT NOT NULL DEFAULT '',
    healed BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE INDEX IF NOT EXISTS idx_cold_store_events_at ON cold_store_events (at DESC);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE ON cold_store_events TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE cold_store_events_id_seq TO qubesight_app;
    END IF;
END $$;
