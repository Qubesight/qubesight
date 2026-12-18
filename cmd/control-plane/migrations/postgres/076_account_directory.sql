-- 2.0.119: Account directory (Identity & Access -> Account directory, Community). Database account -> real person mapping: so that alerts and tickets can
-- answer "who is the person behind this account?". Scope is optional (server, database type, client IP for shared
-- accounts); the most specific rule wins (internal/directory). Deletion is soft (deleted_at); every change goes to account_directory_events.

CREATE TABLE IF NOT EXISTS account_directory (
    id BIGSERIAL PRIMARY KEY,
    db_user VARCHAR(255) NOT NULL,
    server VARCHAR(255) NOT NULL DEFAULT '',
    db_type VARCHAR(32) NOT NULL DEFAULT '',
    client_ip VARCHAR(64) NOT NULL DEFAULT '',
    person_name VARCHAR(255) NOT NULL DEFAULT '',
    mail VARCHAR(320) NOT NULL DEFAULT '',
    department VARCHAR(255) NOT NULL DEFAULT '',
    manager_name VARCHAR(255) NOT NULL DEFAULT '',
    manager_mail VARCHAR(320) NOT NULL DEFAULT '',
    note TEXT NOT NULL DEFAULT '',
    kind VARCHAR(16) NOT NULL DEFAULT 'person',      -- person | service | shared
    source VARCHAR(16) NOT NULL DEFAULT 'manual',    -- manual | csv | ldap
    created_by VARCHAR(255) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_by VARCHAR(255) NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deleted_at TIMESTAMPTZ,
    deleted_by VARCHAR(255) NOT NULL DEFAULT '',
    CONSTRAINT account_directory_kind_chk CHECK (kind IN ('person', 'service', 'shared')),
    CONSTRAINT account_directory_source_chk CHECK (source IN ('manual', 'csv', 'ldap'))
);

-- A single active rule for the same scope (case-insensitive); deleted rows do not count.
CREATE UNIQUE INDEX IF NOT EXISTS account_directory_scope_uq
    ON account_directory (lower(db_user), lower(server), lower(db_type), client_ip) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS account_directory_user_idx ON account_directory (lower(db_user)) WHERE deleted_at IS NULL;

CREATE TABLE IF NOT EXISTS account_directory_events (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL,
    action VARCHAR(16) NOT NULL,                     -- create | update | delete
    actor VARCHAR(255) NOT NULL DEFAULT '',
    at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    before JSONB,
    after JSONB
);
CREATE INDEX IF NOT EXISTS account_directory_events_acc_idx ON account_directory_events (account_id, at DESC);
