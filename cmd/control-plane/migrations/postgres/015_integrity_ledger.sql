-- QubeSight integrity ledger (015): sealing of activity logs by time window (hash chain + Ed25519) and
-- verification runs. Both tables are append-only: a violation record found in the past cannot be deleted.

CREATE OR REPLACE FUNCTION integrity_append_only() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION '% is append-only (% blocked)', TG_TABLE_NAME, TG_OP USING ERRCODE = 'insufficient_privilege';
END;
$$ LANGUAGE plpgsql;

CREATE TABLE IF NOT EXISTS integrity_ledger (
    seq BIGINT PRIMARY KEY,
    table_name VARCHAR(64) NOT NULL,
    window_start TIMESTAMPTZ NOT NULL,
    window_end TIMESTAMPTZ NOT NULL,
    row_count BIGINT NOT NULL,
    sum_digest CHAR(16) NOT NULL,
    xor_digest CHAR(16) NOT NULL,
    columns_digest CHAR(16) NOT NULL DEFAULT '',
    min_event_ts TIMESTAMPTZ,
    max_event_ts TIMESTAMPTZ,
    sealed_at TIMESTAMPTZ NOT NULL,
    sealed_by VARCHAR(64) NOT NULL DEFAULT 'system',
    prev_hash CHAR(64) NOT NULL,
    row_hash CHAR(64) NOT NULL,
    signature TEXT NOT NULL DEFAULT '',
    key_id VARCHAR(32) NOT NULL DEFAULT '',
    CONSTRAINT uq_integrity_ledger_window UNIQUE (table_name, window_start)
);
CREATE INDEX IF NOT EXISTS idx_integrity_ledger_window ON integrity_ledger (table_name, window_start);

CREATE TABLE IF NOT EXISTS integrity_runs (
    id BIGSERIAL PRIMARY KEY,
    kind VARCHAR(16) NOT NULL,
    trigger VARCHAR(16) NOT NULL,
    started_at TIMESTAMPTZ NOT NULL,
    finished_at TIMESTAMPTZ NOT NULL,
    windows_checked INT NOT NULL DEFAULT 0,
    windows_ok INT NOT NULL DEFAULT 0,
    windows_warn INT NOT NULL DEFAULT 0,
    windows_violation INT NOT NULL DEFAULT 0,
    windows_purged INT NOT NULL DEFAULT 0,
    audit_chain_ok BOOLEAN,
    audit_chain_checked BIGINT NOT NULL DEFAULT 0,
    ledger_chain_ok BOOLEAN,
    ledger_chain_checked BIGINT NOT NULL DEFAULT 0,
    verdict VARCHAR(16) NOT NULL,
    summary JSONB NOT NULL DEFAULT '{}'::jsonb,
    performed_by VARCHAR(128) NOT NULL DEFAULT 'system'
);
CREATE INDEX IF NOT EXISTS idx_integrity_runs_time ON integrity_runs (started_at DESC);

DO $$
DECLARE t TEXT;
BEGIN
    FOREACH t IN ARRAY ARRAY['integrity_ledger', 'integrity_runs'] LOOP
        EXECUTE format('DROP TRIGGER IF EXISTS trg_%s_no_update_delete ON %I', t, t);
        EXECUTE format('CREATE TRIGGER trg_%s_no_update_delete BEFORE UPDATE OR DELETE ON %I FOR EACH ROW EXECUTE FUNCTION integrity_append_only()', t, t);
        EXECUTE format('DROP TRIGGER IF EXISTS trg_%s_no_truncate ON %I', t, t);
        EXECUTE format('CREATE TRIGGER trg_%s_no_truncate BEFORE TRUNCATE ON %I FOR EACH STATEMENT EXECUTE FUNCTION integrity_append_only()', t, t);
    END LOOP;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        REVOKE UPDATE, DELETE, TRUNCATE ON integrity_ledger, integrity_runs FROM qubesight_app;
        GRANT SELECT, INSERT ON integrity_ledger, integrity_runs TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE integrity_runs_id_seq TO qubesight_app;
    END IF;
END $$;
