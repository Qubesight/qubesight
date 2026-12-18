-- QubeSight backup and disaster recovery (016): backup runs, restore rehearsals / DR drills.

CREATE TABLE IF NOT EXISTS backup_runs (
    id BIGSERIAL PRIMARY KEY,
    kind VARCHAR(16) NOT NULL,                 -- postgres | clickhouse
    trigger VARCHAR(16) NOT NULL,              -- schedule | manual
    started_at TIMESTAMPTZ NOT NULL,
    finished_at TIMESTAMPTZ,
    status VARCHAR(16) NOT NULL DEFAULT 'running',   -- running | success | failed
    error TEXT NOT NULL DEFAULT '',
    file_name VARCHAR(255) NOT NULL DEFAULT '',
    size_bytes BIGINT NOT NULL DEFAULT 0,
    sha256 CHAR(64) NOT NULL DEFAULT '',
    tables INT NOT NULL DEFAULT 0,
    rows BIGINT NOT NULL DEFAULT 0,
    destinations JSONB NOT NULL DEFAULT '[]'::jsonb,
    detail JSONB NOT NULL DEFAULT '{}'::jsonb,
    verified_at TIMESTAMPTZ,
    verify_ok BOOLEAN,
    verify_summary JSONB NOT NULL DEFAULT '{}'::jsonb,
    performed_by VARCHAR(128) NOT NULL DEFAULT 'system'
);
CREATE INDEX IF NOT EXISTS idx_backup_runs_time ON backup_runs (started_at DESC);
CREATE INDEX IF NOT EXISTS idx_backup_runs_kind ON backup_runs (kind, status, started_at DESC);

-- DR drills: append-only (a past drill record cannot be changed).
CREATE TABLE IF NOT EXISTS dr_drills (
    id BIGSERIAL PRIMARY KEY,
    drill_type VARCHAR(16) NOT NULL,           -- restore | failover | tabletop
    source VARCHAR(16) NOT NULL DEFAULT 'manual',    -- auto | manual
    performed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    performed_by VARCHAR(128) NOT NULL DEFAULT 'system',
    scope TEXT NOT NULL DEFAULT '',
    result VARCHAR(16) NOT NULL,               -- pass | partial | fail
    measured_rto_minutes NUMERIC(10,2),
    measured_rpo_minutes NUMERIC(10,2),
    backup_run_id BIGINT,
    notes TEXT NOT NULL DEFAULT '',
    detail JSONB NOT NULL DEFAULT '{}'::jsonb
);
CREATE INDEX IF NOT EXISTS idx_dr_drills_time ON dr_drills (performed_at DESC);

DO $$
BEGIN
    DROP TRIGGER IF EXISTS trg_dr_drills_no_update_delete ON dr_drills;
    CREATE TRIGGER trg_dr_drills_no_update_delete BEFORE UPDATE OR DELETE ON dr_drills FOR EACH ROW EXECUTE FUNCTION integrity_append_only();
    DROP TRIGGER IF EXISTS trg_dr_drills_no_truncate ON dr_drills;
    CREATE TRIGGER trg_dr_drills_no_truncate BEFORE TRUNCATE ON dr_drills FOR EACH STATEMENT EXECUTE FUNCTION integrity_append_only();
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        REVOKE UPDATE, DELETE, TRUNCATE ON dr_drills FROM qubesight_app;
        GRANT SELECT, INSERT ON dr_drills TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE dr_drills_id_seq TO qubesight_app;
    END IF;
END $$;
