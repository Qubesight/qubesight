-- 2.0.122: Person sync from a database. Runs a SINGLE read-only SELECT on a customer's database and fills the account directory
-- (employee number / user name -> e-mail, name, department, manager). Each source has its own connection (password encrypted), query, column mapping, schedule and
-- run history. A directory row knows which source it came from by source_id (a row that disappears from the source is only marked, not deleted).
-- All idempotent and additive; safe on a live HA cluster (new tables + a column that can stay empty, old code does not see the column).

CREATE TABLE IF NOT EXISTS directory_db_sources (
    id BIGSERIAL PRIMARY KEY,
    name VARCHAR(120) NOT NULL,
    engine VARCHAR(16) NOT NULL,                              -- postgresql | mysql | sqlserver | oracle
    host VARCHAR(253) NOT NULL,
    port INTEGER NOT NULL,
    database_name VARCHAR(128) NOT NULL DEFAULT '',           -- Oracle service name / PostgreSQL and SQL Server database / MySQL schema
    username VARCHAR(128) NOT NULL DEFAULT '',
    password_enc TEXT NOT NULL DEFAULT '',                    -- secrets.Encrypt; never returned
    tls_mode VARCHAR(16) NOT NULL DEFAULT 'verify',           -- disable | prefer | require | verify (same meaning as for scan targets)
    tls_ca_pem TEXT NOT NULL DEFAULT '',
    query_sql TEXT NOT NULL DEFAULT '',
    mapping JSONB NOT NULL DEFAULT '{}',                      -- field -> result column (empty: automatically from the header aliases)
    source_wins BOOLEAN NOT NULL DEFAULT FALSE,               -- overwrite hand-edited entries
    schedule_mode VARCHAR(8) NOT NULL DEFAULT 'off',          -- off | daily
    schedule_time VARCHAR(5) NOT NULL DEFAULT '03:00',        -- HH:MM (UTC)
    next_run_at TIMESTAMPTZ,
    lease_until TIMESTAMPTZ,                                  -- the lease of the running run (a single node in a cluster)
    last_run_at TIMESTAMPTZ,
    last_state VARCHAR(12) NOT NULL DEFAULT '',               -- '' | ok | failed | running
    last_error TEXT NOT NULL DEFAULT '',
    last_error_en TEXT NOT NULL DEFAULT '',
    last_counts JSONB NOT NULL DEFAULT '{}',
    created_by VARCHAR(255) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_by VARCHAR(255) NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT directory_db_sources_sched_chk CHECK (schedule_mode IN ('off', 'daily'))
);
CREATE UNIQUE INDEX IF NOT EXISTS directory_db_sources_name_uq ON directory_db_sources (lower(name));
CREATE INDEX IF NOT EXISTS directory_db_sources_due_idx ON directory_db_sources (next_run_at) WHERE schedule_mode <> 'off';

CREATE TABLE IF NOT EXISTS directory_db_sync_runs (
    id BIGSERIAL PRIMARY KEY,
    source_id BIGINT NOT NULL,
    trigger VARCHAR(12) NOT NULL DEFAULT 'manual',            -- manual | schedule
    actor VARCHAR(255) NOT NULL DEFAULT '',
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ,
    state VARCHAR(12) NOT NULL DEFAULT 'running',             -- running | ok | failed
    rows_read INTEGER NOT NULL DEFAULT 0,
    created INTEGER NOT NULL DEFAULT 0,
    updated INTEGER NOT NULL DEFAULT 0,
    unchanged INTEGER NOT NULL DEFAULT 0,
    removed INTEGER NOT NULL DEFAULT 0,
    protected INTEGER NOT NULL DEFAULT 0,
    row_errors INTEGER NOT NULL DEFAULT 0,
    truncated BOOLEAN NOT NULL DEFAULT FALSE,
    error TEXT NOT NULL DEFAULT '',
    error_en TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS directory_db_sync_runs_src_idx ON directory_db_sync_runs (source_id, started_at DESC);

ALTER TABLE account_directory ADD COLUMN IF NOT EXISTS source_id BIGINT;
CREATE INDEX IF NOT EXISTS account_directory_source_id_idx ON account_directory (source_id) WHERE source_id IS NOT NULL AND deleted_at IS NULL;
