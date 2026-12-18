-- 2.0.124: Automations (Enterprise). The first type: DML/DDL/DCL activity on a sensitive table -> is there a change record -> if not find the person -> open a person ticket.
-- The rule, evaluation (run) and item records are here; the ticket itself is in person_tickets (origin 'automation').

CREATE TABLE IF NOT EXISTS automation_rules (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    kind TEXT NOT NULL DEFAULT 'sensitive_activity',
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    mode TEXT NOT NULL DEFAULT 'preview' CHECK (mode IN ('preview','approval','automatic')),
    config JSONB NOT NULL DEFAULT '{}'::jsonb,
    state TEXT NOT NULL DEFAULT 'ok' CHECK (state IN ('ok','error')),
    last_error TEXT NOT NULL DEFAULT '',
    consecutive_failures INTEGER NOT NULL DEFAULT 0,
    notice TEXT NOT NULL DEFAULT '',                    -- visible warning code (upper limit, no change source ...)
    notice_at TIMESTAMPTZ,
    cursor_at TEXT NOT NULL DEFAULT '',                 -- activity cursor: ingest time (UTC, ms) + log_id; if empty it is set to "now" on the first round
    cursor_log_id TEXT NOT NULL DEFAULT '',
    running_since TIMESTAMPTZ,                          -- a single evaluation across the cluster: this rule is running now
    last_run_at TIMESTAMPTZ,
    last_run_id BIGINT NOT NULL DEFAULT 0,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_by TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_automation_rules_name ON automation_rules (lower(name));

CREATE TABLE IF NOT EXISTS automation_settings (
    id SMALLINT PRIMARY KEY DEFAULT 0 CHECK (id = 0),
    paused BOOLEAN NOT NULL DEFAULT FALSE,              -- "pause all automations" (kill switch)
    paused_by TEXT NOT NULL DEFAULT '',
    paused_at TIMESTAMPTZ
);
INSERT INTO automation_settings (id) VALUES (0) ON CONFLICT (id) DO NOTHING;

CREATE TABLE IF NOT EXISTS automation_runs (
    id BIGSERIAL PRIMARY KEY,
    rule_id BIGINT NOT NULL REFERENCES automation_rules(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('scheduled','preview')),
    mode TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ,
    window_from TIMESTAMPTZ,
    window_to TIMESTAMPTZ,
    counts JSONB NOT NULL DEFAULT '{}'::jsonb,
    sens_version TEXT NOT NULL DEFAULT '',              -- digest of the sensitive table set used
    sens_tables INTEGER NOT NULL DEFAULT 0,
    notes JSONB NOT NULL DEFAULT '[]'::jsonb,
    error TEXT NOT NULL DEFAULT '',
    actor TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_automation_runs_rule ON automation_runs (rule_id, id DESC);

CREATE TABLE IF NOT EXISTS automation_items (
    id BIGSERIAL PRIMARY KEY,
    run_id BIGINT NOT NULL REFERENCES automation_runs(id) ON DELETE CASCADE,
    rule_id BIGINT NOT NULL REFERENCES automation_rules(id) ON DELETE CASCADE,
    person_name TEXT NOT NULL DEFAULT '',
    person_mail TEXT NOT NULL DEFAULT '',
    db_user TEXT NOT NULL DEFAULT '',
    os_user TEXT NOT NULL DEFAULT '',
    server TEXT NOT NULL DEFAULT '',
    db_name TEXT NOT NULL DEFAULT '',
    object TEXT NOT NULL DEFAULT '',
    class TEXT NOT NULL DEFAULT '',
    ops TEXT NOT NULL DEFAULT '',                       -- "UPDATE 5, INSERT 2" (no statement text or values)
    cnt INTEGER NOT NULL DEFAULT 0,
    first_at TIMESTAMPTZ,
    last_at TIMESTAMPTZ,
    decision TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    change_key TEXT NOT NULL DEFAULT '',
    ticket_id TEXT NOT NULL DEFAULT '',
    sample_log_id TEXT NOT NULL DEFAULT '',
    engine TEXT NOT NULL DEFAULT '',
    client_ip TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_automation_items_run ON automation_items (run_id, id);
CREATE INDEX IF NOT EXISTS idx_automation_items_rule ON automation_items (rule_id, decision, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_automation_items_ticket ON automation_items (ticket_id) WHERE ticket_id <> '';

-- Origin of the person ticket: 'automation' (origin_ref "<rule id>:<period>").
ALTER TABLE person_tickets DROP CONSTRAINT IF EXISTS person_tickets_origin_check;
ALTER TABLE person_tickets ADD CONSTRAINT person_tickets_origin_check CHECK (origin IN ('alert','report','assistant','manual','automation'));
