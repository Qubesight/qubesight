-- 2.0.140: old names of removed (duplicate) ready-made reports. Deep links with the old name (/reports?open=<name>), old API clients, scheduled deliveries and
-- report alerts are directed to the remaining report (or to the customer's own copy). The row is written by the report_dedupe step (report_catalog_migrations: report_dedupe_2_0_140).
-- Additive and idempotent (safe on a live HA cluster); the old version does not recognise the table and ignores it (no DROP is needed for rollback).

CREATE TABLE IF NOT EXISTS report_aliases (
    old_key     TEXT        PRIMARY KEY,           -- old report name, lower case (reportNameKey)
    old_name    TEXT        NOT NULL,
    target_name TEXT        NOT NULL,              -- now lives under this name
    reason      TEXT        NOT NULL DEFAULT '',   -- merged | kept_as_copy
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON report_aliases TO qubesight_app;
    END IF;
END $$;
