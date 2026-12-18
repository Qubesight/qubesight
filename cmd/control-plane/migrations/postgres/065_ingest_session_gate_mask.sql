-- QubeSight (065): two features for the ingest policy.
-- * Masked recording: per-rule "mask" - the SQL values of a matching event are replaced with a placeholder before storage.
-- * Session-conditional recording: the new action SESSION_GATE - the events of a session that matches the rule are not written until an identity change (SET ROLE,
-- SET SESSION AUTHORIZATION, EXECUTE AS ...) occurs in the session; the change and what follows are written. "params" holds action-specific settings
-- (e.g. {"trigger": "<extra trigger pattern>"}).
-- ingest_session_switches: the state of sessions that change identity (read back if the worker restarts or the Kafka partition moves to another worker);
-- a session not seen for 24 hours is deleted. It only adds.

ALTER TABLE ingest_policy_rules ADD COLUMN IF NOT EXISTS mask BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE ingest_policy_rules ADD COLUMN IF NOT EXISTS params JSONB NOT NULL DEFAULT '{}'::jsonb;

CREATE TABLE IF NOT EXISTS ingest_session_switches (
    session_key TEXT PRIMARY KEY,               -- server IP | session id
    effective_role TEXT NOT NULL DEFAULT '',     -- empty: the session returned to its own identity (RESET ROLE) or the role is unknown
    switched_at TIMESTAMPTZ NOT NULL,
    last_seen TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS ingest_session_switches_seen_idx ON ingest_session_switches (last_seen);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON ingest_session_switches TO qubesight_app;
    END IF;
END $$;
