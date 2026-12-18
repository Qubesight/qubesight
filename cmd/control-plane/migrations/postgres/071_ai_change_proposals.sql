-- QubeSight (071): changes proposed from Ask AI and MCP (creating/updating an alert rule, report, scheduled delivery).
-- The model only produces a proposal; the change is applied when the user presses "Apply" on the approval card (or when the MCP client calls the approval tool
-- with the same key). The approval token is single-use, bound to the user (and in MCP to the key) and to the full content of the proposal; only its
-- SHA-256 digest is stored. There is no delete proposal. Whichever cluster node it arrives at, the approval sees the same row.
CREATE TABLE IF NOT EXISTS ai_change_proposals (
    id BIGSERIAL PRIMARY KEY,
    token_hash TEXT NOT NULL UNIQUE,
    user_id TEXT NOT NULL,
    username TEXT NOT NULL,
    via TEXT NOT NULL,                        -- chat | mcp
    api_key_prefix TEXT NOT NULL DEFAULT '',  -- MCP: the key that made the proposal (the approval must also come from the same key)
    tool TEXT NOT NULL,
    payload JSONB NOT NULL,
    payload_hash TEXT NOT NULL,
    summary JSONB NOT NULL DEFAULT '{}'::jsonb,
    status TEXT NOT NULL DEFAULT 'pending',   -- pending | applied | failed | cancelled
    result JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    decided_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS ai_change_proposals_user_idx ON ai_change_proposals (username, created_at DESC);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE ON ai_change_proposals TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE ai_change_proposals_id_seq TO qubesight_app;
    END IF;
END $$;
