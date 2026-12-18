-- QubeSight Assurance (018): sensitive data scan (active discovery).
--
-- Classification rules are extended: column name rules and value rules (regex / list, with validator). Old rows
-- (table name, word list) keep the same meaning as the default values.
ALTER TABLE sensitivity_rules ADD COLUMN IF NOT EXISTS target VARCHAR(8) NOT NULL DEFAULT 'table';
ALTER TABLE sensitivity_rules ADD COLUMN IF NOT EXISTS kind VARCHAR(8) NOT NULL DEFAULT 'tokens';
ALTER TABLE sensitivity_rules ADD COLUMN IF NOT EXISTS pattern TEXT NOT NULL DEFAULT '';
ALTER TABLE sensitivity_rules ADD COLUMN IF NOT EXISTS list_values JSONB NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE sensitivity_rules ADD COLUMN IF NOT EXISTS validator VARCHAR(24) NOT NULL DEFAULT '';
ALTER TABLE sensitivity_rules ADD COLUMN IF NOT EXISTS min_ratio INT NOT NULL DEFAULT 0;
ALTER TABLE sensitivity_rules ADD COLUMN IF NOT EXISTS min_matches INT NOT NULL DEFAULT 0;
ALTER TABLE sensitivity_rules ADD COLUMN IF NOT EXISTS name_hints JSONB NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE sensitivity_rules ADD COLUMN IF NOT EXISTS match_mode VARCHAR(8) NOT NULL DEFAULT '';

-- Scan targets: the monitored database servers. Discovered automatically from logs (source=auto); the user only enters the credential.
-- The password is stored encrypted with AES-256-GCM and never returned from the API.
CREATE TABLE IF NOT EXISTS scan_targets (
    id VARCHAR(40) PRIMARY KEY,
    engine VARCHAR(16) NOT NULL,
    host VARCHAR(255) NOT NULL DEFAULT '',
    port INT NOT NULL DEFAULT 0,
    display_name VARCHAR(255) NOT NULL DEFAULT '',
    asset VARCHAR(255) NOT NULL DEFAULT '',
    source VARCHAR(8) NOT NULL DEFAULT 'auto',
    seen_dbs JSONB NOT NULL DEFAULT '[]'::jsonb,
    seen_ports JSONB NOT NULL DEFAULT '[]'::jsonb,
    events BIGINT NOT NULL DEFAULT 0,
    first_seen TIMESTAMPTZ,
    last_seen TIMESTAMPTZ,
    overrides JSONB NOT NULL DEFAULT '[]'::jsonb,
    service_name VARCHAR(128) NOT NULL DEFAULT '',
    tls_mode VARCHAR(8) NOT NULL DEFAULT 'prefer',
    username VARCHAR(128) NOT NULL DEFAULT '',
    password_enc TEXT NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    include_dbs JSONB NOT NULL DEFAULT '[]'::jsonb,
    exclude_dbs JSONB NOT NULL DEFAULT '[]'::jsonb,
    content_scan BOOLEAN NOT NULL DEFAULT TRUE,
    sample_rows INT NOT NULL DEFAULT 0,
    interval_hours INT NOT NULL DEFAULT 0,
    status VARCHAR(24) NOT NULL DEFAULT 'needs_credentials',
    server_version VARCHAR(255) NOT NULL DEFAULT '',
    last_scan_at TIMESTAMPTZ,
    next_scan_at TIMESTAMPTZ,
    last_error TEXT NOT NULL DEFAULT '',
    last_error_kind VARCHAR(16) NOT NULL DEFAULT '',
    consecutive_failures INT NOT NULL DEFAULT 0,
    lease_until TIMESTAMPTZ,
    cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
    created_by VARCHAR(128) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_scan_targets_endpoint ON scan_targets (engine, host, port);
CREATE INDEX IF NOT EXISTS idx_scan_targets_due ON scan_targets (next_scan_at) WHERE enabled;

-- Databases on the target (those read from the engine when connected + those seen in the logs).
CREATE TABLE IF NOT EXISTS scan_databases (
    target_id VARCHAR(40) NOT NULL REFERENCES scan_targets(id) ON DELETE CASCADE,
    db_name VARCHAR(255) NOT NULL,
    source VARCHAR(8) NOT NULL DEFAULT 'scan',
    tables INT NOT NULL DEFAULT 0,
    columns INT NOT NULL DEFAULT 0,
    sampled_tables INT NOT NULL DEFAULT 0,
    findings INT NOT NULL DEFAULT 0,
    last_scan_at TIMESTAMPTZ,
    last_error TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (target_id, db_name)
);

-- Scan runs (history).
CREATE TABLE IF NOT EXISTS scan_runs (
    id BIGSERIAL PRIMARY KEY,
    target_id VARCHAR(40) NOT NULL REFERENCES scan_targets(id) ON DELETE CASCADE,
    trigger VARCHAR(12) NOT NULL DEFAULT 'schedule',
    started_by VARCHAR(128) NOT NULL DEFAULT 'system',
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ,
    status VARCHAR(12) NOT NULL DEFAULT 'running',
    dbs INT NOT NULL DEFAULT 0,
    tables INT NOT NULL DEFAULT 0,
    columns INT NOT NULL DEFAULT 0,
    sampled_tables INT NOT NULL DEFAULT 0,
    findings INT NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT '',
    details JSONB NOT NULL DEFAULT '{}'::jsonb
);
CREATE INDEX IF NOT EXISTS idx_scan_runs_target ON scan_runs (target_id, started_at DESC);

-- Findings: sensitive data evidence at column (or table name) level. The raw value is not stored; only the match count, ratio and the matched
-- name word or masked value shape (matched).
CREATE TABLE IF NOT EXISTS scan_findings (
    target_id VARCHAR(40) NOT NULL REFERENCES scan_targets(id) ON DELETE CASCADE,
    db_name VARCHAR(255) NOT NULL,
    schema_name VARCHAR(255) NOT NULL DEFAULT '',
    table_name VARCHAR(255) NOT NULL,
    column_name VARCHAR(255) NOT NULL DEFAULT '',
    rule_id VARCHAR(64) NOT NULL,
    rule_name VARCHAR(160) NOT NULL DEFAULT '',
    label VARCHAR(16) NOT NULL DEFAULT '',
    level VARCHAR(12) NOT NULL DEFAULT 'low',
    score INT NOT NULL DEFAULT 0,
    how VARCHAR(8) NOT NULL DEFAULT 'name',
    data_type VARCHAR(64) NOT NULL DEFAULT '',
    object_type VARCHAR(12) NOT NULL DEFAULT 'TABLE',
    sampled INT NOT NULL DEFAULT 0,
    matches INT NOT NULL DEFAULT 0,
    ratio NUMERIC(5,1) NOT NULL DEFAULT 0,
    matched VARCHAR(64) NOT NULL DEFAULT '',
    regulations JSONB NOT NULL DEFAULT '[]'::jsonb,
    run_id BIGINT NOT NULL DEFAULT 0,
    first_seen TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_seen TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (target_id, db_name, schema_name, table_name, column_name, rule_id)
);
CREATE INDEX IF NOT EXISTS idx_scan_findings_label ON scan_findings (label, level);
CREATE INDEX IF NOT EXISTS idx_scan_findings_table ON scan_findings (target_id, db_name, table_name);
