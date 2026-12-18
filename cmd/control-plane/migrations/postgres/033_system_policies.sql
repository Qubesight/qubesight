-- QubeSight (033): system policies (PARSER_RULE / IGNORE / ALERT / DB_ALERT; the Vector parsing configuration and the worker's DB_ALERT
-- rules are generated from them) are moved to PostgreSQL. There cannot be two rules with the same condition (pattern + type). On existing installations the rules
-- in ClickHouse are transferred once at control-plane start. It only adds.

CREATE TABLE IF NOT EXISTS system_policies (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name TEXT NOT NULL,
    regex_pattern TEXT NOT NULL,
    policy_type TEXT NOT NULL,
    severity TEXT NOT NULL DEFAULT '',
    field_mappings TEXT NOT NULL DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS system_policies_condition_uq ON system_policies (policy_type, md5(regex_pattern));

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON system_policies TO qubesight_app;
    END IF;
END $$;
