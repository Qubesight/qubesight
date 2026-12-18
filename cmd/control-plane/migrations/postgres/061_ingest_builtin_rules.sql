-- QubeSight (061): the BUILT-IN rules of the ingest policy. The rule's matching logic and texts are in code (worker/ingest_builtin.go);
-- here only the row present on every installation, the customer's on/off choice and the counter of events the rule did not write (ignored) are kept.
-- aws_rdsadmin: ignores the local sessions of Amazon RDS/Aurora's own management user rdsadmin (Database Activity Streams and CloudWatch
-- audit logs). DEFAULT OFF: rdsadmin activity is recorded (some audits require this); the customer turns it on.
-- Seeding is ON CONFLICT DO NOTHING: added on a new installation and on upgrade, the existing row (the customer's choice and counter) is not overwritten.
-- There is no delete path (the API only turns it on/off); if the row is missing anyway, the control-plane and worker add it again from the list in code (as off).
CREATE TABLE IF NOT EXISTS ingest_builtin_rules (
    id TEXT PRIMARY KEY,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    ignored_total BIGINT NOT NULL DEFAULT 0,
    last_ignored_at TIMESTAMPTZ,
    changed_at TIMESTAMPTZ,
    changed_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO ingest_builtin_rules (id, enabled) VALUES ('aws_rdsadmin', FALSE) ON CONFLICT (id) DO NOTHING;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE ON ingest_builtin_rules TO qubesight_app;
    END IF;
END $$;
