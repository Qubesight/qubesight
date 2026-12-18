-- QubeSight (069): change ticket reconciliation (Enterprise).
-- ticket_sources: ServiceNow / Jira / REST / CSV sources; the secret value (password, API token) is encrypted in secret_enc and does not come back from the API.
-- change_tickets: change records synchronised from the sources (approval status and planned window).
-- change_matches: the matching of change events such as DDL/DCL with a record. status:
-- matched (automatic, high score) | candidate (awaits review) | unapproved (no approved record)
-- confirmed (a person approved) | rejected (a person rejected -> unapproved) | accepted (unapproved but accepted with a justification)
-- change_match_state: settings and the event cursor (received_at, log_id).
CREATE TABLE IF NOT EXISTS ticket_sources (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    config JSONB NOT NULL DEFAULT '{}'::jsonb,
    secret_enc TEXT NOT NULL DEFAULT '',
    sync_minutes INTEGER NOT NULL DEFAULT 15,
    sync_cursor TIMESTAMPTZ,
    last_sync_at TIMESTAMPTZ,
    last_sync_ok BOOLEAN,
    last_sync_error TEXT NOT NULL DEFAULT '',
    last_sync_count INTEGER NOT NULL DEFAULT 0,
    created_by TEXT NOT NULL DEFAULT '',
    updated_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS change_tickets (
    id BIGSERIAL PRIMARY KEY,
    source_id BIGINT NOT NULL REFERENCES ticket_sources(id) ON DELETE CASCADE,
    ticket_key TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT '',
    approved BOOLEAN NOT NULL DEFAULT FALSE,
    requester TEXT NOT NULL DEFAULT '',
    assignee TEXT NOT NULL DEFAULT '',
    targets TEXT NOT NULL DEFAULT '',
    url TEXT NOT NULL DEFAULT '',
    planned_start TIMESTAMPTZ,
    planned_end TIMESTAMPTZ,
    source_updated_at TIMESTAMPTZ,
    synced_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (source_id, ticket_key)
);
CREATE INDEX IF NOT EXISTS change_tickets_key_idx ON change_tickets (upper(ticket_key));
CREATE INDEX IF NOT EXISTS change_tickets_window_idx ON change_tickets (planned_start, planned_end) WHERE approved;

CREATE TABLE IF NOT EXISTS change_matches (
    seq BIGSERIAL UNIQUE,
    log_id TEXT PRIMARY KEY,
    event_time TIMESTAMPTZ NOT NULL,
    db_user TEXT NOT NULL DEFAULT '',
    server TEXT NOT NULL DEFAULT '',
    db_name TEXT NOT NULL DEFAULT '',
    objects TEXT NOT NULL DEFAULT '',
    verb TEXT NOT NULL DEFAULT '',
    cls TEXT NOT NULL DEFAULT '',
    client TEXT NOT NULL DEFAULT '',
    program TEXT NOT NULL DEFAULT '',
    sql_text TEXT NOT NULL DEFAULT '',
    ticket_id BIGINT REFERENCES change_tickets(id) ON DELETE SET NULL,
    ticket_key TEXT NOT NULL DEFAULT '',
    score REAL NOT NULL DEFAULT 0,
    method TEXT NOT NULL DEFAULT '',
    reasons JSONB NOT NULL DEFAULT '[]'::jsonb,
    candidates JSONB NOT NULL DEFAULT '[]'::jsonb,
    status TEXT NOT NULL,
    decided_by TEXT NOT NULL DEFAULT '',
    decided_at TIMESTAMPTZ,
    note TEXT NOT NULL DEFAULT '',
    matched_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS change_matches_status_idx ON change_matches (status, event_time DESC);
CREATE INDEX IF NOT EXISTS change_matches_time_idx ON change_matches (event_time DESC);

CREATE TABLE IF NOT EXISTS change_match_state (
    id INTEGER PRIMARY KEY DEFAULT 0 CHECK (id = 0),
    settings JSONB NOT NULL DEFAULT '{}'::jsonb,
    cursor_at TEXT NOT NULL DEFAULT '',
    cursor_log_id TEXT NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
    tickets_seen_at TIMESTAMPTZ,
    last_run_at TIMESTAMPTZ,
    last_error TEXT NOT NULL DEFAULT '',
    updated_by TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON ticket_sources, change_tickets, change_matches, change_match_state TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE ticket_sources_id_seq, change_tickets_id_seq, change_matches_seq_seq TO qubesight_app;
    END IF;
END $$;
