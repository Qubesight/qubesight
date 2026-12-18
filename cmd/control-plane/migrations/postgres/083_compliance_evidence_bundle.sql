-- 2.0.124: Compliance report evidence bundle + control customisations.
-- compliance_run_files: the files of the bundle (the image at the moment the run finished; raw deflate, streamed into the ZIP with CreateRaw). compliance_run_bundles:
-- the bundle's summary (state, snapshot/live, size, manifest digest). Both are tied to the run: when a run is deleted (retention: last N runs) the bundle is deleted too.
-- compliance_control_overrides: per-control customisation (evidence/exception report change, extra filter, exclusion, manual status); only the administrator writes.
-- compliance_run_notes: the reviewer's note per run + control (does not change the computed status).
CREATE TABLE IF NOT EXISTS compliance_run_bundles (
    run_id BIGINT PRIMARY KEY REFERENCES compliance_runs(id) ON DELETE CASCADE,
    state TEXT NOT NULL DEFAULT 'ready',            -- generating | ready | failed
    live BOOLEAN NOT NULL DEFAULT FALSE,            -- true: produced AFTER the run with a live query (may differ from the PDF)
    include_events BOOLEAN NOT NULL DEFAULT FALSE,
    max_rows INTEGER NOT NULL DEFAULT 0,
    file_count INTEGER NOT NULL DEFAULT 0,
    truncated_files INTEGER NOT NULL DEFAULT 0,
    stored_bytes BIGINT NOT NULL DEFAULT 0,         -- compressed total of the files (close to the ZIP size)
    manifest_sha256 TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    error TEXT NOT NULL DEFAULT '',
    error_en TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS compliance_run_files (
    run_id BIGINT NOT NULL REFERENCES compliance_runs(id) ON DELETE CASCADE,
    path TEXT NOT NULL,
    ord INTEGER NOT NULL DEFAULT 0,
    kind TEXT NOT NULL,
    rows BIGINT NOT NULL DEFAULT 0,
    total BIGINT NOT NULL DEFAULT 0,
    truncated BOOLEAN NOT NULL DEFAULT FALSE,
    sha256 TEXT NOT NULL DEFAULT '',                -- SHA-256 of the plain content
    size BIGINT NOT NULL DEFAULT 0,                 -- size of the plain content
    crc32 BIGINT NOT NULL DEFAULT 0,
    data BYTEA NOT NULL,                            -- ham deflate
    PRIMARY KEY (run_id, path)
);

CREATE TABLE IF NOT EXISTS compliance_control_overrides (
    framework TEXT NOT NULL,
    control_key TEXT NOT NULL,
    override JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_by TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (framework, control_key)
);

CREATE TABLE IF NOT EXISTS compliance_run_notes (
    run_id BIGINT NOT NULL REFERENCES compliance_runs(id) ON DELETE CASCADE,
    framework TEXT NOT NULL,
    control_key TEXT NOT NULL,
    note TEXT NOT NULL DEFAULT '',
    noted_by TEXT NOT NULL DEFAULT '',
    noted_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (run_id, framework, control_key)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON compliance_run_bundles, compliance_run_files, compliance_control_overrides, compliance_run_notes TO qubesight_app;
    END IF;
END $$;
