-- QubeSight cold tier (028): activity logs are transferred in 10-minute blocks to a locked (S3 Object Lock, COMPLIANCE) store.
-- The locked copy is the proof of immutability, the backup and the query source of old data that has dropped out of the hot tier. These tables hold only progress and
-- verification results; the real record is the locked files in the store.
--
-- The old "integrity ledger" (015: hourly seal, hash chain, mutation trail) was replaced by this design and is removed. This migration is not append-only:
-- if you go back to 2.0.47 or earlier the old version's integrity screen cannot find the table (the rest of the service is not affected).

CREATE TABLE IF NOT EXISTS cold_blocks (
    block_start TIMESTAMPTZ NOT NULL,
    kind VARCHAR(8) NOT NULL,                  -- blk: lines coming into the block | fin: finalised Guardium live lines
    rows BIGINT NOT NULL DEFAULT 0,
    days TEXT[] NOT NULL DEFAULT '{}',         -- event days of the files (YYYYMMDD)
    digest VARCHAR(80) NOT NULL DEFAULT '',    -- row count:total:XOR (read back from the written files)
    columns JSONB NOT NULL DEFAULT '[]'::jsonb,-- ad:tip (dosya şeması)
    manifest_key TEXT NOT NULL DEFAULT '',
    exported_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    exported_by VARCHAR(64) NOT NULL DEFAULT '',
    verified_at TIMESTAMPTZ,
    status VARCHAR(16) NOT NULL DEFAULT 'pending', -- pending | ok | violation | cold_only
    detail TEXT NOT NULL DEFAULT '',
    violation JSONB,
    PRIMARY KEY (block_start, kind)
);
CREATE INDEX IF NOT EXISTS idx_cold_blocks_status ON cold_blocks (status, block_start);
CREATE INDEX IF NOT EXISTS idx_cold_blocks_verified ON cold_blocks (verified_at NULLS FIRST, block_start);

CREATE TABLE IF NOT EXISTS cold_verify_runs (
    id BIGSERIAL PRIMARY KEY,
    started_at TIMESTAMPTZ NOT NULL,
    finished_at TIMESTAMPTZ NOT NULL,
    trigger VARCHAR(16) NOT NULL DEFAULT 'schedule',
    performed_by VARCHAR(128) NOT NULL DEFAULT 'system',
    blocks BIGINT NOT NULL DEFAULT 0,
    ok BIGINT NOT NULL DEFAULT 0,
    violations BIGINT NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_cold_verify_runs_time ON cold_verify_runs (started_at DESC);

-- The append-only trigger function under a generic name (dr_drills uses it too); the function with the old name goes away with the ledger.
CREATE OR REPLACE FUNCTION qs_append_only() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION '% is append-only (% blocked)', TG_TABLE_NAME, TG_OP USING ERRCODE = 'insufficient_privilege';
END;
$$ LANGUAGE plpgsql;

DO $$
BEGIN
    IF to_regclass('public.dr_drills') IS NOT NULL THEN
        DROP TRIGGER IF EXISTS trg_dr_drills_no_update_delete ON dr_drills;
        CREATE TRIGGER trg_dr_drills_no_update_delete BEFORE UPDATE OR DELETE ON dr_drills FOR EACH ROW EXECUTE FUNCTION qs_append_only();
        DROP TRIGGER IF EXISTS trg_dr_drills_no_truncate ON dr_drills;
        CREATE TRIGGER trg_dr_drills_no_truncate BEFORE TRUNCATE ON dr_drills FOR EACH STATEMENT EXECUTE FUNCTION qs_append_only();
    END IF;
END $$;

-- The old integrity ledger and the setting/rule bound to it are removed.
DROP TABLE IF EXISTS integrity_ledger;
DROP TABLE IF EXISTS integrity_runs;
DROP FUNCTION IF EXISTS integrity_append_only();
DELETE FROM system_settings WHERE key = 'integrity_hash_columns';
UPDATE alerts SET status = 'resolved', resolved_at = NOW(), resolved_by = 'system', resolution = 'retired'
    WHERE rule_id = 'health-integrity' AND status IN ('open', 'acknowledged');
DELETE FROM alert_rules WHERE id = 'health-integrity';

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE ON cold_blocks, cold_verify_runs TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE cold_verify_runs_id_seq TO qubesight_app;
    END IF;
END $$;
