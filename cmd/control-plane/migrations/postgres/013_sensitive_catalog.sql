-- QubeSight Assurance (013): sensitive data catalog and classification rules.

-- Classification rules: built-in rules are defined in code; this table holds custom rules and the disabling of
-- built-in rules.
CREATE TABLE IF NOT EXISTS sensitivity_rules (
    id VARCHAR(64) PRIMARY KEY,
    name VARCHAR(160) NOT NULL,
    label VARCHAR(16) NOT NULL,
    weight INT NOT NULL DEFAULT 60,
    tokens JSONB NOT NULL DEFAULT '[]'::jsonb,
    prefixes JSONB NOT NULL DEFAULT '[]'::jsonb,
    regulations JSONB NOT NULL DEFAULT '[]'::jsonb,
    description TEXT NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    built_in BOOLEAN NOT NULL DEFAULT FALSE,
    created_by VARCHAR(128) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Sensitive data catalog: automatic (rule-based) and manual (data owner/administrator) labels.
CREATE TABLE IF NOT EXISTS sensitive_catalog (
    db_name VARCHAR(255) NOT NULL DEFAULT '',
    obj VARCHAR(255) NOT NULL,
    level VARCHAR(12) NOT NULL,
    score INT NOT NULL DEFAULT 0,
    labels JSONB NOT NULL DEFAULT '[]'::jsonb,
    regulations JSONB NOT NULL DEFAULT '[]'::jsonb,
    basis JSONB NOT NULL DEFAULT '[]'::jsonb,
    source VARCHAR(12) NOT NULL DEFAULT 'auto',
    object_type VARCHAR(24) NOT NULL DEFAULT '',
    set_by VARCHAR(128) NOT NULL DEFAULT '',
    note TEXT NOT NULL DEFAULT '',
    first_seen TIMESTAMPTZ,
    last_seen TIMESTAMPTZ,
    events BIGINT NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (db_name, obj)
);
CREATE INDEX IF NOT EXISTS idx_sensitive_catalog_level ON sensitive_catalog (level, events DESC);
CREATE INDEX IF NOT EXISTS idx_sensitive_catalog_source ON sensitive_catalog (source);
