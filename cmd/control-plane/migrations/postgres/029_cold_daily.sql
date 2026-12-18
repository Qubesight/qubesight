-- QubeSight cold tier (029): daily merging. The 10-minute block files are written with a short lock (30 days); when the event day is finalised the blocks of that day
-- are merged into a single daily file and the lock of that file is extended to ColdYears years. Reports read the daily files; the block files
-- are deleted when their short locks expire. It only adds (the 028 tables are kept).

ALTER TABLE cold_blocks ADD COLUMN IF NOT EXISTS merged_days TEXT[] NOT NULL DEFAULT '{}'; -- event days that have moved to the daily file
ALTER TABLE cold_blocks ADD COLUMN IF NOT EXISTS lock_until TIMESTAMPTZ;                   -- lock end of the block files (known)
ALTER TABLE cold_blocks ADD COLUMN IF NOT EXISTS purged_at TIMESTAMPTZ;                    -- block files were deleted (the data is in the daily file)
CREATE INDEX IF NOT EXISTS idx_cold_blocks_unmerged ON cold_blocks (block_start) WHERE rows > 0 AND NOT (merged_days @> days);
CREATE INDEX IF NOT EXISTS idx_cold_blocks_purge ON cold_blocks (block_start) WHERE rows > 0 AND purged_at IS NULL;

CREATE TABLE IF NOT EXISTS cold_days (
    day CHAR(8) NOT NULL,                         -- event day (UTC, YYYYMMDD)
    batch INT NOT NULL,                           -- 1: the day itself; 2, 3...: late rows arriving after finalisation
    data_key TEXT NOT NULL,
    rows BIGINT NOT NULL,
    digest VARCHAR(80) NOT NULL,                  -- same as that of the source block files (row count:total:XOR)
    columns JSONB NOT NULL DEFAULT '[]'::jsonb,
    sources JSONB NOT NULL DEFAULT '[]'::jsonb,   -- [{block_start, kind}]
    manifest_key TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_by VARCHAR(64) NOT NULL DEFAULT '',
    retain_until TIMESTAMPTZ,                     -- the long lock was set (NULL: not yet set, will be retried)
    PRIMARY KEY (day, batch)
);
CREATE INDEX IF NOT EXISTS idx_cold_days_retain ON cold_days (created_at) WHERE retain_until IS NULL;

CREATE TABLE IF NOT EXISTS cold_day_checks (
    day CHAR(8) PRIMARY KEY,
    verified_at TIMESTAMPTZ,
    status VARCHAR(16) NOT NULL DEFAULT 'pending', -- pending | ok | violation | cold_only
    detail TEXT NOT NULL DEFAULT '',
    violation JSONB
);
CREATE INDEX IF NOT EXISTS idx_cold_day_checks_verified ON cold_day_checks (verified_at NULLS FIRST, day);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE ON cold_days, cold_day_checks TO qubesight_app;
    END IF;
END $$;
