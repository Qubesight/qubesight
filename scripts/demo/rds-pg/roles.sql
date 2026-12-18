-- Roles for the QubeSight discovery test on appdb. Run as the RDS master user AFTER schema.sql (and seed.sql), connected to appdb.
-- Passwords are psql variables read from files (never typed on the command line or stored here):
--   psql "host=<endpoint> dbname=appdb user=<master> sslmode=verify-full sslrootcert=global-bundle.pem" -v ON_ERROR_STOP=1 \
--        -v scan_pw="$(cat ~/.qs/scan.pw)" -v app_pw="$(cat ~/.qs/app.pw)" -v report_pw="$(cat ~/.qs/report.pw)" -f roles.sql
-- Re-runnable: existing roles get the new password and their grants are rebuilt.
--
--   qs_scan    QubeSight discovery scan account: LOGIN, CONNECT on appdb, USAGE on public + billing, SELECT on their tables. Nothing else:
--              not a member of any role, no CREATE anywhere, read-only by default, few connections. This is all the scanner needs
--              (it reads information_schema / pg_class statistics and SELECTs a sample of rows in a READ ONLY transaction).
--   qs_app     workload application account (workload.sh): reads, DML on the business tables, may create tables in schema scratch (DDL/GRANT tests).
--   qs_report  workload reporting account (workload.sh): SELECT only.
--
-- Alternative for the scan account on PostgreSQL 14+: GRANT pg_read_all_data TO qs_scan; instead of the per-schema grants below. It covers
-- every current and future schema/table in every database (fewer surprises when the application adds a schema) but is broader than the
-- tables in scope and also allows reading schemas you may not want scanned; on RDS the master user can grant it. Keep the explicit grants
-- when least privilege per schema is the requirement.

\set ON_ERROR_STOP 1

SELECT format('CREATE ROLE %I LOGIN', r) FROM unnest(ARRAY['qs_scan','qs_app','qs_report']) r
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r) \gexec

ALTER ROLE qs_scan   LOGIN NOCREATEDB NOCREATEROLE NOINHERIT CONNECTION LIMIT 5  PASSWORD :'scan_pw';
ALTER ROLE qs_app    LOGIN NOCREATEDB NOCREATEROLE NOINHERIT CONNECTION LIMIT 20 PASSWORD :'app_pw';
ALTER ROLE qs_report LOGIN NOCREATEDB NOCREATEROLE NOINHERIT CONNECTION LIMIT 10 PASSWORD :'report_pw';
-- The scanner already opens READ ONLY transactions; this makes the account read-only even for a hand-typed session.
ALTER ROLE qs_scan SET default_transaction_read_only = on;
ALTER ROLE qs_scan SET statement_timeout = '60s';

-- (Defaults are NOSUPERUSER / NOREPLICATION; they are not repeated because the RDS master may not set those attributes.)
-- Start from nothing (re-run safe), then grant exactly what is needed.
REVOKE ALL ON ALL TABLES IN SCHEMA public, billing FROM qs_scan, qs_app, qs_report;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public, billing FROM qs_scan, qs_app, qs_report;
REVOKE ALL ON SCHEMA public, billing FROM qs_scan, qs_app, qs_report;
SELECT format('REVOKE ALL ON DATABASE %I FROM qs_scan, qs_app, qs_report', current_database()) \gexec
-- Do not let every role connect to appdb (PUBLIC has CONNECT by default); only the accounts granted below.
SELECT format('REVOKE CONNECT ON DATABASE %I FROM PUBLIC', current_database()) \gexec

-- ---- qs_scan: discovery (read-only)
SELECT format('GRANT CONNECT ON DATABASE %I TO qs_scan', current_database()) \gexec
GRANT USAGE ON SCHEMA public, billing TO qs_scan;
GRANT SELECT ON ALL TABLES IN SCHEMA public, billing TO qs_scan;
-- Tables the master user creates later are readable too (only for objects created by the role running this script).
ALTER DEFAULT PRIVILEGES IN SCHEMA public, billing GRANT SELECT ON TABLES TO qs_scan;

-- ---- qs_report: read-only reporting
SELECT format('GRANT CONNECT ON DATABASE %I TO qs_report', current_database()) \gexec
GRANT USAGE ON SCHEMA public, billing TO qs_report;
GRANT SELECT ON ALL TABLES IN SCHEMA public, billing TO qs_report;

-- ---- qs_app: application (DML on business tables, DDL only in scratch)
SELECT format('GRANT CONNECT ON DATABASE %I TO qs_app', current_database()) \gexec
GRANT USAGE ON SCHEMA public, billing TO qs_app;
GRANT SELECT ON ALL TABLES IN SCHEMA public, billing TO qs_app;
GRANT INSERT, UPDATE, DELETE ON public.orders, public.customers, billing.payments, billing.invoices TO qs_app;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA public, billing TO qs_app;
-- CREATE (not ownership): qs_app owns the tables it creates there and can GRANT/REVOKE on them; works for the RDS master without SET ROLE.
REVOKE ALL ON SCHEMA scratch FROM qs_scan, qs_app, qs_report;
GRANT USAGE, CREATE ON SCHEMA scratch TO qs_app;
GRANT USAGE ON SCHEMA scratch TO qs_report;

-- Show what each account ended up with (the scan account must list only CONNECT, USAGE and SELECT).
SELECT grantee, table_schema, count(DISTINCT table_name) AS tables, string_agg(DISTINCT privilege_type, ',') AS privileges
FROM information_schema.role_table_grants WHERE grantee IN ('qs_scan','qs_app','qs_report') GROUP BY 1, 2 ORDER BY 1, 2;
