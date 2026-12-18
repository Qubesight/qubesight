-- 2.0.139: personal UI preferences (such as dashboard layout). The row is bound to the signed-in account's user name (auth_users.username; local, LDAP and SSO accounts
-- use the same field, see assistant_sessions.username); two accounts never share a row. It is not a product setting: only its owner reads/writes it.
-- Additive and idempotent (safe on a live HA cluster); it enters backup and restore automatically with the PostgreSQL dump. Cluster/downgrade note:
-- the old version does not recognise this table and ignores it (no DROP is needed for rollback). When an account is deleted its rows are deleted by the application.

CREATE TABLE IF NOT EXISTS user_preferences (
    username TEXT NOT NULL,
    pref_key TEXT NOT NULL,
    value JSONB NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (username, pref_key)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON user_preferences TO qubesight_app;
    END IF;
END $$;
