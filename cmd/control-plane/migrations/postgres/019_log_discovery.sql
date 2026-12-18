-- Sensitive data discovery from logs: evidence extracted from the SQL texts in the audit logs (column names, literal values).
-- The raw SQL and raw values are not stored; only the column name, rule, match count/ratio and the masked value shape are kept.

-- Findings: evidence at object (database + object name in the log) and column level. The key is the same as the key in the log inventory (dash_object_access):
-- catalog merging does no fuzzy matching.
CREATE TABLE IF NOT EXISTS log_findings (
    db_name VARCHAR(255) NOT NULL DEFAULT '',
    obj VARCHAR(255) NOT NULL,
    column_name VARCHAR(255) NOT NULL,                 -- '*' = the value could not be bound to a column (e.g. an INSERT without a column list)
    rule_id VARCHAR(64) NOT NULL,
    rule_name VARCHAR(160) NOT NULL DEFAULT '',
    label VARCHAR(16) NOT NULL DEFAULT '',
    level VARCHAR(12) NOT NULL DEFAULT 'low',
    score INT NOT NULL DEFAULT 0,
    how VARCHAR(8) NOT NULL DEFAULT 'name',            -- name | value
    sampled INT NOT NULL DEFAULT 0,                    -- value evidence: distinct values examined; name evidence: statements examined for the object
    matches INT NOT NULL DEFAULT 0,                    -- value evidence: matching values; name evidence: statements containing the column
    ratio NUMERIC(5,1) NOT NULL DEFAULT 0,
    matched VARCHAR(64) NOT NULL DEFAULT '',           -- name evidence: the matched word; value evidence: the masked shape
    regulations JSONB NOT NULL DEFAULT '[]'::jsonb,
    engine VARCHAR(16) NOT NULL DEFAULT '',
    asset VARCHAR(255) NOT NULL DEFAULT '',
    statements INT NOT NULL DEFAULT 0,                 -- number of distinct statements examined for the object
    run_id BIGINT NOT NULL DEFAULT 0,
    first_seen TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_seen TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (db_name, obj, column_name, rule_id)
);
CREATE INDEX IF NOT EXISTS idx_log_findings_label ON log_findings (label, level);
CREATE INDEX IF NOT EXISTS idx_log_findings_run ON log_findings (run_id);

-- Analysis runs (history and latest state).
CREATE TABLE IF NOT EXISTS log_mining_runs (
    id BIGSERIAL PRIMARY KEY,
    trigger VARCHAR(12) NOT NULL DEFAULT 'schedule',
    started_by VARCHAR(128) NOT NULL DEFAULT 'system',
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ,
    status VARCHAR(12) NOT NULL DEFAULT 'running',      -- running | ok | partial | failed | unchanged | cancelled
    window_from TIMESTAMPTZ,
    window_to TIMESTAMPTZ,
    rows_scanned BIGINT NOT NULL DEFAULT 0,
    statements INT NOT NULL DEFAULT 0,
    objects INT NOT NULL DEFAULT 0,
    findings INT NOT NULL DEFAULT 0,
    sensitive_objects INT NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT '',
    signature TEXT NOT NULL DEFAULT '',
    details JSONB NOT NULL DEFAULT '{}'::jsonb
);
CREATE INDEX IF NOT EXISTS idx_log_mining_runs_started ON log_mining_runs (started_at DESC);
