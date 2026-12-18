-- QubeSight (072): Assistant chat sessions (2.0.98). Each user's past chats are stored on the server; only the owner sees and can delete them.
-- Deletion is permanent (the session and its messages; ON DELETE CASCADE). The audit record is separate: every question, sign-in and deletion is written to the audit log,
-- and when a session is deleted the audit rows are NOT deleted. Retention: until the user deletes.
-- Approval tokens (ai_change_proposals) are not stored here; only the proposal's id and digest stay in the message's meta field.
CREATE TABLE IF NOT EXISTS assistant_sessions (
    id TEXT PRIMARY KEY,                          -- rastgele 128 bit (hex)
    user_id TEXT NOT NULL,
    username TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS assistant_sessions_user_idx ON assistant_sessions (username, updated_at DESC);

CREATE TABLE IF NOT EXISTS assistant_messages (
    id BIGSERIAL PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES assistant_sessions(id) ON DELETE CASCADE,
    role TEXT NOT NULL,                           -- user | assistant
    content TEXT NOT NULL DEFAULT '',
    meta JSONB NOT NULL DEFAULT '{}'::jsonb,      -- assistant: reports, decision, model/provider, token, tool steps, proposal summaries, error
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS assistant_messages_session_idx ON assistant_messages (session_id, id);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON assistant_sessions TO qubesight_app;
        GRANT SELECT, INSERT, UPDATE, DELETE ON assistant_messages TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE assistant_messages_id_seq TO qubesight_app;
    END IF;
END $$;
