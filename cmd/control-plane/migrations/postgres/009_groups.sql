-- QubeSight group catalog. Guardium is an optional, one-time import source.
CREATE SEQUENCE IF NOT EXISTS qubesight_group_id_seq START WITH 1000000000;
CREATE TABLE IF NOT EXISTS qubesight_groups (
    group_id BIGINT PRIMARY KEY,
    description TEXT NOT NULL,
    type TEXT NOT NULL,
    type_id INTEGER NOT NULL DEFAULT 0,
    application TEXT NOT NULL DEFAULT 'Public',
    tuple_count INTEGER NOT NULL DEFAULT 1,
    hierarchical BOOLEAN NOT NULL DEFAULT FALSE,
    source TEXT NOT NULL DEFAULT 'qubesight',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS qubesight_groups_type_idx ON qubesight_groups (type);
CREATE TABLE IF NOT EXISTS qubesight_group_members (
    group_id BIGINT NOT NULL REFERENCES qubesight_groups(group_id) ON DELETE CASCADE,
    member TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (group_id, member)
);
CREATE TABLE IF NOT EXISTS qubesight_group_catalog_state (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
