-- 2.0.119: Ticket to a person (Enterprise, capability ai_tickets). The person BEHIND suspicious account activity is asked by e-mail; the reply is
-- added to the ticket, the language model (or a rule-based fallback) classifies the reply, and reminders and administrator escalation run in a loop.
-- Note: "change_tickets" (069) READS the customer's change system; these are QubeSight's own person tickets.

CREATE SEQUENCE IF NOT EXISTS person_ticket_seq START 1001;

CREATE TABLE IF NOT EXISTS person_tickets (
    id TEXT PRIMARY KEY,                                   -- TCK-1001
    person_name TEXT NOT NULL DEFAULT '',                  -- person snapshot (the ticket stays the same even if the directory changes later)
    person_mail TEXT NOT NULL DEFAULT '',
    person_department TEXT NOT NULL DEFAULT '',
    manager_name TEXT NOT NULL DEFAULT '',
    manager_mail TEXT NOT NULL DEFAULT '',
    person_kind TEXT NOT NULL DEFAULT '',                  -- person | owner (the owner of a service account)
    person_source TEXT NOT NULL DEFAULT '',                -- manual | ldap | csv | typed
    db_user TEXT NOT NULL DEFAULT '',
    db_server TEXT NOT NULL DEFAULT '',
    db_type TEXT NOT NULL DEFAULT '',
    client_ip TEXT NOT NULL DEFAULT '',
    subject TEXT NOT NULL DEFAULT '',
    severity TEXT NOT NULL DEFAULT 'medium' CHECK (severity IN ('info','low','medium','high','critical')),
    status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','awaiting_reply','replied','follow_up_sent','reminded','escalated','closed')),
    origin TEXT NOT NULL DEFAULT 'manual' CHECK (origin IN ('alert','report','assistant','manual')),
    origin_ref TEXT NOT NULL DEFAULT '',                   -- alert ids (1,2,3), report name or assistant session
    dedupe_key TEXT NOT NULL DEFAULT '',                   -- person + origin: if an open ticket exists a new one is not opened, evidence is added
    lang TEXT NOT NULL DEFAULT 'tr',
    reopen JSONB NOT NULL DEFAULT '{}'::jsonb,             -- the query that reopens the evidence in Investigate / the report
    ai_class TEXT NOT NULL DEFAULT '',                     -- explained_consistent | explained_no_record | vague | denies
    ai_reason_tr TEXT NOT NULL DEFAULT '',
    ai_reason_en TEXT NOT NULL DEFAULT '',
    ai_next TEXT NOT NULL DEFAULT '',                      -- close | follow_up | escalate | wait
    ai_draft_tr TEXT NOT NULL DEFAULT '',                  -- draft of the follow-up question for an unclear reply
    ai_draft_en TEXT NOT NULL DEFAULT '',
    ai_source TEXT NOT NULL DEFAULT '',                    -- llm | rules
    ai_change_note TEXT NOT NULL DEFAULT '',               -- the result of the change record check (plain text)
    ai_at TIMESTAMPTZ,
    attention BOOLEAN NOT NULL DEFAULT FALSE,
    attention_reason TEXT NOT NULL DEFAULT '',
    reminders_sent INTEGER NOT NULL DEFAULT 0,
    awaiting_since TIMESTAMPTZ,                            -- the send time of the unanswered first question/follow-up question
    last_out_at TIMESTAMPTZ,                               -- the last mail sent to the person (reminders included)
    replied_at TIMESTAMPTZ,
    escalated_at TIMESTAMPTZ,
    root_message_id TEXT NOT NULL DEFAULT '',              -- the Message-ID of the first mail (In-Reply-To/References for threading)
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_activity_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    closed_by TEXT NOT NULL DEFAULT '',
    closed_why TEXT NOT NULL DEFAULT '',
    closed_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_person_tickets_status ON person_tickets (status, last_activity_at DESC);
-- A single OPEN ticket for the same person + the same origin (in a race the second insert conflicts, the caller uses the existing one).
CREATE UNIQUE INDEX IF NOT EXISTS uq_person_tickets_open_key ON person_tickets (dedupe_key) WHERE status <> 'closed' AND dedupe_key <> '';

CREATE TABLE IF NOT EXISTS person_ticket_messages (
    id BIGSERIAL PRIMARY KEY,
    ticket_id TEXT NOT NULL REFERENCES person_tickets(id) ON DELETE CASCADE,
    direction TEXT NOT NULL CHECK (direction IN ('out','in','system')),
    kind TEXT NOT NULL CHECK (kind IN ('question','reply','follow_up','reminder','escalation','note')),
    author TEXT NOT NULL DEFAULT '',                       -- user name, 'system', or the replying address
    to_addr TEXT NOT NULL DEFAULT '',
    subject TEXT NOT NULL DEFAULT '',
    body TEXT NOT NULL DEFAULT '',                         -- plain text; NEVER rendered as HTML (the reply link is added at send time)
    with_link BOOLEAN NOT NULL DEFAULT FALSE,              -- the reply link is added at send time
    mail_message_id TEXT NOT NULL DEFAULT '',
    in_reply_to TEXT NOT NULL DEFAULT '',
    send_state TEXT NOT NULL DEFAULT 'none' CHECK (send_state IN ('none','pending','sent','failed','not_sent')),
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    next_attempt_at TIMESTAMPTZ,
    sent_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_person_ticket_messages_ticket ON person_ticket_messages (ticket_id, id);
CREATE INDEX IF NOT EXISTS idx_person_ticket_messages_pending ON person_ticket_messages (next_attempt_at) WHERE send_state IN ('pending','failed');

CREATE TABLE IF NOT EXISTS person_ticket_evidence (
    id BIGSERIAL PRIMARY KEY,
    ticket_id TEXT NOT NULL REFERENCES person_tickets(id) ON DELETE CASCADE,
    event_time TIMESTAMPTZ,
    server TEXT NOT NULL DEFAULT '',
    db_user TEXT NOT NULL DEFAULT '',
    client_ip TEXT NOT NULL DEFAULT '',
    verb TEXT NOT NULL DEFAULT '',
    object TEXT NOT NULL DEFAULT '',
    statement TEXT NOT NULL DEFAULT '',                    -- shortened (at most 500 characters)
    rows_n BIGINT NOT NULL DEFAULT 0,
    source TEXT NOT NULL DEFAULT '',                       -- alert:12 | report:Ad | row
    added_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_person_ticket_evidence_ticket ON person_ticket_evidence (ticket_id, id);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON person_tickets, person_ticket_messages, person_ticket_evidence TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE person_ticket_seq, person_ticket_messages_id_seq, person_ticket_evidence_id_seq TO qubesight_app;
    END IF;
END $$;
