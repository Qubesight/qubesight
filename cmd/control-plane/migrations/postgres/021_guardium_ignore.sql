-- QubeSight Assurance (021): "shall we ignore it?" suggestions for excessive Guardium activity and single-use action links (EE-13).
--
-- It only adds (expand-only): the previous version does not know these tables and works without problems with the new schema.
-- The tokens of action links are NEVER stored in plain text; only their SHA-256 digests are kept.

-- Suggestion: the suggestion to ignore a tuple (DB user, source program, client IP, [server IP, service name]) and its outcome.
CREATE TABLE IF NOT EXISTS guardium_ignore_proposals (
    id VARCHAR(40) PRIMARY KEY,
    alert_id BIGINT,
    fingerprint VARCHAR(240) NOT NULL DEFAULT '',
    status VARCHAR(16) NOT NULL DEFAULT 'pending',      -- pending | applying | applied | declined | closed | failed
    review_required BOOLEAN NOT NULL DEFAULT FALSE,     -- true: cannot be applied with one click from the mail (violation / sensitive access / protected user ...)
    review_reasons JSONB NOT NULL DEFAULT '[]'::jsonb,
    tuple JSONB NOT NULL,
    tuple_key VARCHAR(64) NOT NULL,
    evidence JSONB NOT NULL DEFAULT '{}'::jsonb,
    mode VARCHAR(24) NOT NULL DEFAULT 'stap_session',   -- suggested ignore level (the user can change it on the approval page)
    source VARCHAR(16) NOT NULL DEFAULT 'detector',     -- detector | manual
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    claimed_at TIMESTAMPTZ,                             -- application started (status=applying)
    attempts INT NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    decided_by VARCHAR(160) NOT NULL DEFAULT '',
    decided_via VARCHAR(16) NOT NULL DEFAULT '',        -- mail | ui | mobile | system
    decided_at TIMESTAMPTZ,
    decision_note TEXT NOT NULL DEFAULT '',
    snooze_until TIMESTAMPTZ,                           -- a rejected tuple is not suggested again until this time
    rule_id BIGINT
);
CREATE INDEX IF NOT EXISTS idx_ign_prop_status ON guardium_ignore_proposals (status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_ign_prop_tuple ON guardium_ignore_proposals (tuple_key, created_at DESC);
-- At most one pending/being-applied suggestion at a time for a tuple.
CREATE UNIQUE INDEX IF NOT EXISTS uq_ign_prop_open ON guardium_ignore_proposals (tuple_key) WHERE status IN ('pending', 'applying');

-- Single-use, time-limited action link tokens (only the digest is stored).
CREATE TABLE IF NOT EXISTS guardium_ignore_tokens (
    id VARCHAR(40) PRIMARY KEY,
    proposal_id VARCHAR(40) NOT NULL REFERENCES guardium_ignore_proposals(id) ON DELETE CASCADE,
    action VARCHAR(16) NOT NULL,                        -- ignore | dismiss
    token_hash CHAR(64) NOT NULL UNIQUE,
    channel VARCHAR(40) NOT NULL DEFAULT '',            -- the notification channel the token was generated for
    outbox_id BIGINT,                                   -- the queue record the token was generated for (on a retry the old ones are invalidated)
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    used_at TIMESTAMPTZ,
    used_ip VARCHAR(64) NOT NULL DEFAULT '',
    used_ua VARCHAR(255) NOT NULL DEFAULT '',
    revoked_at TIMESTAMPTZ,
    fail_count INT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_ign_tok_prop ON guardium_ignore_tokens (proposal_id);

-- The active ignore entries QubeSight wrote to Guardium (tuple group members). Revert and expiry run from here.
CREATE TABLE IF NOT EXISTS guardium_ignore_rules (
    id BIGSERIAL PRIMARY KEY,
    proposal_id VARCHAR(40),
    tuple JSONB NOT NULL,
    tuple_key VARCHAR(64) NOT NULL,
    member VARCHAR(512) NOT NULL,                       -- the tuple member text written to Guardium
    mode VARCHAR(24) NOT NULL,
    action_name VARCHAR(80) NOT NULL DEFAULT '',
    policy_name VARCHAR(255) NOT NULL DEFAULT '',
    group_desc VARCHAR(255) NOT NULL DEFAULT '',
    rule_desc VARCHAR(255) NOT NULL DEFAULT '',
    status VARCHAR(16) NOT NULL DEFAULT 'active',       -- active | reverted | expired | revert_failed
    created_by VARCHAR(160) NOT NULL DEFAULT '',
    created_via VARCHAR(16) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ,
    reverted_by VARCHAR(160) NOT NULL DEFAULT '',
    reverted_at TIMESTAMPTZ,
    revert_note TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    apply_log JSONB NOT NULL DEFAULT '[]'::jsonb
);
CREATE INDEX IF NOT EXISTS idx_ign_rules_status ON guardium_ignore_rules (status, expires_at);
-- A tuple can have only one active ignore entry at a time.
CREATE UNIQUE INDEX IF NOT EXISTS uq_ign_rules_active ON guardium_ignore_rules (tuple_key, mode) WHERE status = 'active';

-- Settings (single row, JSON).
CREATE TABLE IF NOT EXISTS guardium_ignore_settings (
    id INT PRIMARY KEY DEFAULT 1,
    value JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_by VARCHAR(160) NOT NULL DEFAULT '',
    CHECK (id = 1)
);
