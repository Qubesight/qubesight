-- QubeSight Assurance (025): persistent schema for the restore rehearsal.
--
-- The rehearsal restores the PostgreSQL backup into a temporary schema, verifies it and deletes it. Previously a new schema was created in every rehearsal; because the least-privileged
-- working account (qubesight_app) has no CREATE privilege on the database, on a clean installation the rehearsal always failed with "permission denied for database".
-- This migration creates the persistent qs_drill schema with the administrator account and makes the working account its owner: it creates and deletes the rehearsal tables in this
-- schema, and no extra privilege is needed at the database level. It only adds (expand-only).
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        CREATE SCHEMA IF NOT EXISTS qs_drill AUTHORIZATION qubesight_app;
        ALTER SCHEMA qs_drill OWNER TO qubesight_app;
    ELSE
        CREATE SCHEMA IF NOT EXISTS qs_drill;
    END IF;
END $$;
