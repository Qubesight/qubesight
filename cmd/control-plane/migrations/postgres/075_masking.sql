-- 2.0.101: Sensitive Data -> Masking (Enterprise, capability data_masking). No proxy: masking is done with the database's OWN feature
-- (SQL Server/Azure SQL DDM, Oracle Data Redaction, PostgreSQL Anonymizer; a masked view for MySQL/MongoDB). QubeSight keeps the desired state
-- (masking_rules), applies it or exports the DDL, reads the real state from the catalogue and tracks drift (masking_drift).
-- Design: docs/plans/MASKING_MANAGER_2_0_101.md.

CREATE TABLE IF NOT EXISTS masking_rules (
    id BIGSERIAL PRIMARY KEY,
    target_id VARCHAR(40) NOT NULL REFERENCES scan_targets(id) ON DELETE CASCADE,
    engine VARCHAR(16) NOT NULL,
    db_name VARCHAR(255) NOT NULL DEFAULT '',
    schema_name VARCHAR(255) NOT NULL DEFAULT '',
    table_name VARCHAR(255) NOT NULL,
    column_name VARCHAR(255) NOT NULL,
    data_type VARCHAR(64) NOT NULL DEFAULT '',
    label VARCHAR(16) NOT NULL DEFAULT '',            -- class of the finding: PII | PCI | FIN | PHI | CRED
    rule_id VARCHAR(64) NOT NULL DEFAULT '',          -- the discovery rule that gave rise to the rule (col_card, val_tckn ...)
    method VARCHAR(16) NOT NULL DEFAULT 'native',     -- native (the DB's own mask) | view (masked view)
    func VARCHAR(16) NOT NULL DEFAULT 'full',         -- full | partial | email | random | year | null
    params JSONB NOT NULL DEFAULT '{}'::jsonb,        -- {prefix, suffix, pad, min, max}
    status VARCHAR(16) NOT NULL DEFAULT 'draft',      -- draft | applied | exported | failed | rolled_back | drift
    apply_ddl JSONB NOT NULL DEFAULT '[]'::jsonb,     -- the commands generated at the last preview/apply
    rollback_ddl JSONB NOT NULL DEFAULT '[]'::jsonb,
    last_error TEXT NOT NULL DEFAULT '',
    created_by VARCHAR(255) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    applied_by VARCHAR(255) NOT NULL DEFAULT '',
    applied_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    version INT NOT NULL DEFAULT 1,
    UNIQUE (target_id, db_name, schema_name, table_name, column_name)
);
CREATE INDEX IF NOT EXISTS idx_masking_rules_status ON masking_rules (status);

-- Rule events for audit (apply / revert / export / failed / drift). The rule history in addition to the product audit record.
CREATE TABLE IF NOT EXISTS masking_events (
    id BIGSERIAL PRIMARY KEY,
    rule_id BIGINT REFERENCES masking_rules(id) ON DELETE SET NULL,
    target_id VARCHAR(40) NOT NULL DEFAULT '',
    action VARCHAR(24) NOT NULL,                      -- created | preview | applied | exported | rollback | failed | drift | exemption
    actor VARCHAR(255) NOT NULL DEFAULT '',
    outcome VARCHAR(12) NOT NULL DEFAULT 'success',
    ddl JSONB NOT NULL DEFAULT '[]'::jsonb,
    details JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_masking_events_rule ON masking_events (rule_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_masking_events_time ON masking_events (created_at DESC);

-- The last catalogue read per target (real state) and its difference from the desired state.
CREATE TABLE IF NOT EXISTS masking_drift (
    target_id VARCHAR(40) NOT NULL REFERENCES scan_targets(id) ON DELETE CASCADE,
    db_name VARCHAR(255) NOT NULL DEFAULT '',
    checked_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ok BOOLEAN NOT NULL DEFAULT TRUE,
    error TEXT NOT NULL DEFAULT '',
    masks JSONB NOT NULL DEFAULT '[]'::jsonb,         -- katalogdaki maskeler
    exemptions JSONB NOT NULL DEFAULT '[]'::jsonb,    -- those who can see unmasked
    findings JSONB NOT NULL DEFAULT '[]'::jsonb,      -- fark: removed | changed | target_missing | exemption_granted
    PRIMARY KEY (target_id, db_name)
);

-- A separate, write-privileged credential for masking. The scan credential stays read-only. If empty the target is in the "export DDL only" mode.
ALTER TABLE scan_targets ADD COLUMN IF NOT EXISTS masking_username VARCHAR(128) NOT NULL DEFAULT '';
ALTER TABLE scan_targets ADD COLUMN IF NOT EXISTS masking_password_enc TEXT NOT NULL DEFAULT '';
