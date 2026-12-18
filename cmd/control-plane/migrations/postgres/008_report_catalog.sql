-- User-managed report definitions and deletion markers belong to metadata,
-- not the Vector configuration mount or the analytical ClickHouse store.
CREATE TABLE IF NOT EXISTS report_definitions (
    report_id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    name_key TEXT NOT NULL UNIQUE,
    definition JSONB NOT NULL,
    display_order INTEGER NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS report_deleted_names (
    name_key TEXT PRIMARY KEY,
    deleted_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS report_catalog_migrations (
    migration_key TEXT PRIMARY KEY,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON report_definitions TO qubesight_app;
        GRANT SELECT, INSERT, UPDATE, DELETE ON report_deleted_names TO qubesight_app;
        GRANT SELECT, INSERT, UPDATE, DELETE ON report_catalog_migrations TO qubesight_app;
    END IF;
END $$;
