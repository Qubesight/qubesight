-- QubeSight (031): ingest policies are moved to PostgreSQL. All settings live in PostgreSQL; ClickHouse holds only the incoming data and
-- what derives from it. On existing installations the records in ClickHouse are transferred once at control-plane start (system_settings
-- 'ch_config_copied'). The single-active-policy rule is protected by a partial unique index. It only adds.

CREATE TABLE IF NOT EXISTS ingest_policies (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    source TEXT NOT NULL DEFAULT 'qubesight',      -- qubesight | guardium
    guardium_policy_name TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    rule_count INT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS ingest_policies_name_uq ON ingest_policies (name);
CREATE UNIQUE INDEX IF NOT EXISTS ingest_policies_one_active ON ingest_policies ((TRUE)) WHERE enabled;

CREATE TABLE IF NOT EXISTS ingest_policy_rules (
    policy_id TEXT NOT NULL REFERENCES ingest_policies(id) ON DELETE CASCADE,
    rule_order INT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    action TEXT NOT NULL DEFAULT 'LOG',              -- LOG | IGNORE | DIRECT
    criteria JSONB NOT NULL DEFAULT '[]'::jsonb,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (policy_id, rule_order)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON ingest_policies, ingest_policy_rules TO qubesight_app;
    END IF;
END $$;
