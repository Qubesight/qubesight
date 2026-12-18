-- QubeSight cold tier (091): the fourth independent review (M1, M2, M4, L2, L5). It only adds; 088-090 are not rewritten.
--
-- M4: the VERSION ids of quarantine objects are also pinned in PostgreSQL (the files' are in files JSONB: version / read_version; the manifest's here). Reading and download use the pinned version;
-- a quarantine file that was overwritten or hidden with a delete marker makes verification FAIL and blocks dropping the month.
-- M2: a pending decision can be WITHDRAWN by the administrator (state = 'withdrawn'; who, when, why recorded); a failed decision is withdrawn after 10 minutes (tried_at).
-- L2: the pending event days (days) of acceptance and completion decisions are recorded: the block scope and the day scope are checked against each other.
-- L5: a day check that keeps failing is not selected again every round (exponential backoff).
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS manifest_version TEXT NOT NULL DEFAULT '';
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS manifest_read_version TEXT NOT NULL DEFAULT '';
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS withdrawn_at TIMESTAMPTZ;
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS withdrawn_by VARCHAR(128) NOT NULL DEFAULT '';
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS withdrawn_note TEXT NOT NULL DEFAULT '';
ALTER TABLE cold_late_acks ADD COLUMN IF NOT EXISTS days TEXT[] NOT NULL DEFAULT '{}';
ALTER TABLE cold_day_checks ADD COLUMN IF NOT EXISTS verify_tried_at TIMESTAMPTZ;
ALTER TABLE cold_day_checks ADD COLUMN IF NOT EXISTS verify_fails INTEGER NOT NULL DEFAULT 0;

-- Post-disaster catalogue: if the decision manifest in the locked store and the decision with the same id in PostgreSQL DIFFER (the id was reused after a restore from an old backup) this is a collision:
-- it is not silently skipped, it is recorded here (shown in the status and in an alarm).
CREATE TABLE IF NOT EXISTS cold_catalog_conflicts (
    exception_id BIGINT PRIMARY KEY,
    store_digest TEXT NOT NULL,
    pg_digest TEXT NOT NULL,
    pg_state TEXT NOT NULL,
    detail TEXT NOT NULL DEFAULT '',
    detected_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    resolved_at TIMESTAMPTZ
);

-- M1: quarantine objects and late row records going to the SFTP backup location (encrypted); separate from the day files (backup_log_copies), restore does not load these.
CREATE TABLE IF NOT EXISTS backup_aux_copies (
    dest TEXT NOT NULL,
    object_key TEXT NOT NULL,                  -- kilitli depodaki anahtar (late-exceptions/v1/<id>/... ya da late-records/v1/<id>.json)
    version TEXT NOT NULL DEFAULT '',          -- copied version
    dest_key TEXT NOT NULL,
    bytes BIGINT NOT NULL,
    sha256 VARCHAR(64) NOT NULL,               -- digest of the encrypted file
    key_id VARCHAR(16) NOT NULL,
    copied_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (dest, object_key)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON cold_catalog_conflicts, backup_aux_copies TO qubesight_app;
    END IF;
END $$;
