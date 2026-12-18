-- 2.0.119: Audit -> Compliance report (Enterprise, capability audit_export). A run = parameters + progress + result JSON + the generated PDF.
-- The result JSON (catalogue text included) stores the state at the time of the run: even if the catalogue changes later the past report stays the same. The PDF is in PostgreSQL
-- (like report delivery files); the last N runs are kept (system_settings key compliance_report_keep, default 20), the rest are deleted.
-- status: running | done | failed | cancelled. cancel_requested: cancel request (the run may be on another node; the loop reads it).
CREATE TABLE IF NOT EXISTS compliance_runs (
    id BIGSERIAL PRIMARY KEY,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ,
    status TEXT NOT NULL DEFAULT 'running',
    step TEXT NOT NULL DEFAULT 'prepare',
    progress_done INTEGER NOT NULL DEFAULT 0,
    progress_total INTEGER NOT NULL DEFAULT 0,
    cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
    params JSONB NOT NULL DEFAULT '{}'::jsonb,
    result TEXT,                                   -- the result JSON verbatim (the SHA-256 is over this text; JSONB would disturb the key order)
    totals JSONB NOT NULL DEFAULT '{}'::jsonb,     -- short summary for the list: control counts and framework percentages
    result_sha256 TEXT NOT NULL DEFAULT '',
    pdf BYTEA,
    pdf_sha256 TEXT NOT NULL DEFAULT '',
    pdf_pages INTEGER NOT NULL DEFAULT 0,
    summary_source TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    error_en TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS compliance_runs_created_idx ON compliance_runs (created_at DESC);
CREATE INDEX IF NOT EXISTS compliance_runs_status_idx ON compliance_runs (status) WHERE status = 'running';

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON compliance_runs TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE compliance_runs_id_seq TO qubesight_app;
    END IF;
END $$;
