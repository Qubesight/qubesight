-- 2.0.119: Ticket reply link (decision D1: sessionless, a narrow exception) and ticket settings.
-- The token is NEVER stored raw: only its SHA-256 digest. It is bound to a single ticket and a single recipient, time-limited and usage-limited.

CREATE TABLE IF NOT EXISTS person_ticket_tokens (
    id BIGSERIAL PRIMARY KEY,
    lookup_key CHAR(16) NOT NULL,                          -- the first 16 hex characters of the digest (index); the comparison is constant-time on the full digest
    token_hash CHAR(64) NOT NULL UNIQUE,
    ticket_id TEXT NOT NULL REFERENCES person_tickets(id) ON DELETE CASCADE,
    message_id BIGINT REFERENCES person_ticket_messages(id) ON DELETE SET NULL,  -- the mail the link went to (the preview shows the question in this mail)
    recipient TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    use_count INTEGER NOT NULL DEFAULT 0,
    max_uses INTEGER NOT NULL DEFAULT 5,
    revoked_at TIMESTAMPTZ,
    last_used_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_person_ticket_tokens_lookup ON person_ticket_tokens (lookup_key);
CREATE INDEX IF NOT EXISTS idx_person_ticket_tokens_ticket ON person_ticket_tokens (ticket_id);

CREATE TABLE IF NOT EXISTS person_ticket_settings (
    id INTEGER PRIMARY KEY DEFAULT 0 CHECK (id = 0),
    reply_link_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    token_ttl_days INTEGER NOT NULL DEFAULT 14,
    remind_after_days INTEGER NOT NULL DEFAULT 2,
    escalate_after_days INTEGER NOT NULL DEFAULT 5,
    max_reminders INTEGER NOT NULL DEFAULT 2,
    signature TEXT NOT NULL DEFAULT '',                    -- team name / signature; if empty, "Security Operations" by language
    contact_mail TEXT NOT NULL DEFAULT '',                 -- the address written in the mail while the reply link is off; Reply-To is this too
    include_statement BOOLEAN NOT NULL DEFAULT TRUE,       -- whether the SQL statement is shown in the mail
    updated_by TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
INSERT INTO person_ticket_settings (id) VALUES (0) ON CONFLICT (id) DO NOTHING;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON person_ticket_tokens, person_ticket_settings TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE person_ticket_tokens_id_seq TO qubesight_app;
    END IF;
END $$;
