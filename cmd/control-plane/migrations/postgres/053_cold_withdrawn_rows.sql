-- 2.0.83: recorded withdrawal in the locked archive.
-- The locked store cannot be changed: a row deliberately removed from ClickHouse (e.g. the copy written by a faulty enrichment, after the original row was restored from the locked
-- copy) is recorded here with its reason, approver and time. Verification does not count these rows as "deleted" but
-- as "recorded as withdrawn". The record is not deleted (the table is append-only).
CREATE TABLE IF NOT EXISTS cold_withdrawn_rows (
    log_id VARCHAR(64) PRIMARY KEY,
    event_day VARCHAR(8) NOT NULL,            -- YYYYMMDD (UTC event day)
    replaced_by VARCHAR(64) NOT NULL DEFAULT '', -- the identity of the replacing (restored original) row, if known
    reason TEXT NOT NULL,
    created_by VARCHAR(255) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS cold_withdrawn_rows_day ON cold_withdrawn_rows (event_day);
