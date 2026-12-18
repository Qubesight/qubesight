-- 2.0.139: Database entitlement inventory (docs/ENTITLEMENT_INVENTORY.md). Target = an existing data source (scan_targets); the credential is the scan's.
-- Snapshots are stored normalised; a run whose content is the same as the previous one copies no rows (snapshot_run_id points at the previous one).
-- first_seen is carried over from the previous snapshot for each key ("since when"). When the data source is deleted everything is deleted (CASCADE).

CREATE TABLE IF NOT EXISTS ent_targets (
    target_id VARCHAR(40) PRIMARY KEY REFERENCES scan_targets(id) ON DELETE CASCADE,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    schedule_time VARCHAR(5) NOT NULL DEFAULT '02:30',          -- daily, UTC
    dormant_days INT NOT NULL DEFAULT 90 CHECK (dormant_days BETWEEN 7 AND 3650),
    next_run_at TIMESTAMPTZ,
    lease_until TIMESTAMPTZ,
    last_run_id BIGINT NOT NULL DEFAULT 0,
    last_run_at TIMESTAMPTZ,
    last_state VARCHAR(12) NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    last_error_en TEXT NOT NULL DEFAULT '',
    updated_by VARCHAR(128) NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_ent_targets_due ON ent_targets (next_run_at) WHERE enabled;

CREATE TABLE IF NOT EXISTS ent_runs (
    id BIGSERIAL PRIMARY KEY,
    target_id VARCHAR(40) NOT NULL REFERENCES scan_targets(id) ON DELETE CASCADE,
    trigger VARCHAR(12) NOT NULL DEFAULT 'schedule' CHECK (trigger IN ('manual','schedule')),
    started_by VARCHAR(128) NOT NULL DEFAULT 'system',
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ,
    status VARCHAR(12) NOT NULL DEFAULT 'running' CHECK (status IN ('running','ok','partial','failed')),
    engine VARCHAR(16) NOT NULL DEFAULT '',
    server_version VARCHAR(255) NOT NULL DEFAULT '',
    snapshot_run_id BIGINT NOT NULL DEFAULT 0,                   -- the run that owns the rows (itself or an identical previous run); 0 = no snapshot
    content_hash VARCHAR(64) NOT NULL DEFAULT '',
    principals INT NOT NULL DEFAULT 0,
    memberships INT NOT NULL DEFAULT 0,
    grants INT NOT NULL DEFAULT 0,
    changes INT NOT NULL DEFAULT 0,
    truncated TEXT[] NOT NULL DEFAULT '{}',
    warnings JSONB NOT NULL DEFAULT '[]'::jsonb,
    error TEXT NOT NULL DEFAULT '',
    error_en TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_ent_runs_target ON ent_runs (target_id, id DESC);

CREATE TABLE IF NOT EXISTS ent_principals (
    run_id BIGINT NOT NULL REFERENCES ent_runs(id) ON DELETE CASCADE,
    key TEXT NOT NULL,
    name TEXT NOT NULL,
    scope TEXT NOT NULL DEFAULT '',
    kind VARCHAR(12) NOT NULL,
    can_login BOOLEAN NOT NULL DEFAULT FALSE,
    superuser BOOLEAN NOT NULL DEFAULT FALSE,
    system BOOLEAN NOT NULL DEFAULT FALSE,
    locked BOOLEAN,
    expired BOOLEAN,
    password_changed_at TIMESTAMPTZ,
    valid_until TIMESTAMPTZ,
    last_login TIMESTAMPTZ,
    created_at TIMESTAMPTZ,
    login_key TEXT NOT NULL DEFAULT '',
    attrs JSONB NOT NULL DEFAULT '{}'::jsonb,
    first_seen TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (run_id, key)
);

CREATE TABLE IF NOT EXISTS ent_memberships (
    run_id BIGINT NOT NULL REFERENCES ent_runs(id) ON DELETE CASCADE,
    member_key TEXT NOT NULL,
    role_key TEXT NOT NULL,
    admin_option BOOLEAN NOT NULL DEFAULT FALSE,
    inherit BOOLEAN NOT NULL DEFAULT TRUE,
    first_seen TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (run_id, member_key, role_key)
);

CREATE TABLE IF NOT EXISTS ent_grants (
    run_id BIGINT NOT NULL REFERENCES ent_runs(id) ON DELETE CASCADE,
    grantee_key TEXT NOT NULL,
    privilege TEXT NOT NULL,
    level VARCHAR(10) NOT NULL CHECK (level IN ('server','database','schema','table','column')),
    db TEXT NOT NULL DEFAULT '',
    schema_name TEXT NOT NULL DEFAULT '',
    object TEXT NOT NULL DEFAULT '',
    column_name TEXT NOT NULL DEFAULT '',
    deny BOOLEAN NOT NULL DEFAULT FALSE,
    object_type VARCHAR(24) NOT NULL DEFAULT '',
    grantable BOOLEAN NOT NULL DEFAULT FALSE,
    implicit BOOLEAN NOT NULL DEFAULT FALSE,
    first_seen TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (run_id, grantee_key, privilege, level, db, schema_name, object, column_name, deny)
);
CREATE INDEX IF NOT EXISTS idx_ent_grants_object ON ent_grants (run_id, lower(db), lower(object));

CREATE TABLE IF NOT EXISTS ent_changes (
    id BIGSERIAL PRIMARY KEY,
    target_id VARCHAR(40) NOT NULL REFERENCES scan_targets(id) ON DELETE CASCADE,
    run_id BIGINT NOT NULL,
    at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    kind VARCHAR(24) NOT NULL,
    severity VARCHAR(8) NOT NULL DEFAULT 'low',
    principal_key TEXT NOT NULL DEFAULT '',
    principal_name TEXT NOT NULL DEFAULT '',
    privileged BOOLEAN NOT NULL DEFAULT FALSE,
    sensitive BOOLEAN NOT NULL DEFAULT FALSE,
    subject TEXT NOT NULL DEFAULT '',
    detail JSONB NOT NULL DEFAULT '{}'::jsonb
);
CREATE INDEX IF NOT EXISTS idx_ent_changes_target ON ent_changes (target_id, at DESC);
CREATE INDEX IF NOT EXISTS idx_ent_changes_at ON ent_changes (at DESC);
