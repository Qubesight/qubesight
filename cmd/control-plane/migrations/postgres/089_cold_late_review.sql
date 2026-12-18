-- QubeSight cold tier (089): fixes from the second independent review of the late row work. It only adds; 088 is not rewritten.

-- The approval pins the SET, not the COUNT: the digest of the unlocked row set recorded by verification (count:sum:xor, from the digests of the (log_id, received_at) pairs) is written to the request,
-- the runner recomputes it before writing anything; a row swap is rejected. scope_key: so that a second request cannot be opened for the same pending scope (atomic copy check).
ALTER TABLE cold_late_acks ADD COLUMN IF NOT EXISTS digest TEXT NOT NULL DEFAULT '';
ALTER TABLE cold_late_acks ADD COLUMN IF NOT EXISTS scope_key TEXT NOT NULL DEFAULT '';
ALTER TABLE cold_late_acks ADD COLUMN IF NOT EXISTS error_en TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS uq_cold_late_acks_pending ON cold_late_acks (scope_key) WHERE status IN ('requested', 'running') AND scope_key <> '';

-- The digest of each late row file's (log_id, received_at): how much of the approved set was locked (remaining = approved - locked) is computed from these digests.
ALTER TABLE cold_late_completions ADD COLUMN IF NOT EXISTS tuple_digest TEXT NOT NULL DEFAULT '';

-- If the manifest of an abandoned slot could not yet be invalidated, void_pending = TRUE stays and is retried every round (so that the catalogue rebuild does not record the manifest in the store a second time).
ALTER TABLE cold_late_slots ADD COLUMN IF NOT EXISTS void_pending BOOLEAN NOT NULL DEFAULT FALSE;

-- The English of the completion error (the UI shows both languages).
ALTER TABLE cold_blocks ADD COLUMN IF NOT EXISTS heal_error_en TEXT NOT NULL DEFAULT '';
ALTER TABLE cold_day_checks ADD COLUMN IF NOT EXISTS heal_error_en TEXT NOT NULL DEFAULT '';

-- The "seal without these rows" decision: the out-of-window extra rows of an unsealed day are NOT taken into the archive; the administrator decides, the violation stays PERMANENTLY in the record
-- (row count, digest, sample rows, who/when/note). The decision applies only to the same set (digest); if the set changes the violation is reopened.
CREATE TABLE IF NOT EXISTS cold_late_exceptions (
    id BIGSERIAL PRIMARY KEY,
    day CHAR(8) NOT NULL,                       -- event day (UTC, YYYYMMDD)
    rows BIGINT NOT NULL,                       -- row not taken into the archive
    digest TEXT NOT NULL,                       -- digest of the set (count:sum:xor)
    decided_by VARCHAR(128) NOT NULL,
    decided_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    note TEXT NOT NULL,
    violation JSONB NOT NULL,                   -- the violation at the moment the decision was made (sample rows included)
    object_key TEXT NOT NULL DEFAULT ''         -- the permanent record object in the locked store
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_cold_late_exceptions_day_digest ON cold_late_exceptions (day, digest);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE ON cold_late_exceptions TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE cold_late_exceptions_id_seq TO qubesight_app;
    END IF;
END $$;
