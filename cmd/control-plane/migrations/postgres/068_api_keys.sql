-- QubeSight (068): personal API keys (Enterprise). Today only the MCP endpoint (/api/v1/mcp) accepts them.
-- The key has the form "qsk_<prefix>_<secret>"; only its SHA-256 digest (hash) is stored, the key itself is shown once.
-- The key works with the key owner's account: the role, being disabled and the password-change requirement are read from the account on every request.
CREATE TABLE IF NOT EXISTS api_keys (
    id BIGSERIAL PRIMARY KEY,
    user_id TEXT NOT NULL,
    username TEXT NOT NULL,
    name TEXT NOT NULL,
    prefix TEXT NOT NULL UNIQUE,
    hash TEXT NOT NULL,
    scopes TEXT[] NOT NULL DEFAULT ARRAY['mcp']::TEXT[],
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_used_at TIMESTAMPTZ,
    last_used_ip TEXT NOT NULL DEFAULT '',
    use_count BIGINT NOT NULL DEFAULT 0,
    revoked_at TIMESTAMPTZ,
    revoked_by TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS api_keys_user_idx ON api_keys (user_id);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON api_keys TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE api_keys_id_seq TO qubesight_app;
    END IF;
END $$;
