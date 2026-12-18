-- 2.0.139: Work agents (docs/ORCHESTRATION_AGENTS.md Part B). An agent = a named, stored job for the large model: goal, trigger, tools, limits, mode.
-- Reads are done with the agent's background identity (system:agent:<key>, read_role; an administrator cannot be selected); write tools become proposals for a person's approval
-- (ai_change_proposals.via = 'agent', 7 days), in automatic mode only allow-listed tools are applied without a person. Steps are stored only MASKED.

CREATE TABLE IF NOT EXISTS agents (
    id BIGSERIAL PRIMARY KEY,
    key TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    name_en TEXT NOT NULL DEFAULT '',
    builtin BOOLEAN NOT NULL DEFAULT FALSE,
    goal TEXT NOT NULL DEFAULT '',
    goal_en TEXT NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    mode TEXT NOT NULL DEFAULT 'preview' CHECK (mode IN ('preview','approval','automatic')),
    trigger JSONB NOT NULL DEFAULT '{"type":"manual"}'::jsonb,
    tools TEXT[] NOT NULL DEFAULT '{}',
    limits JSONB NOT NULL DEFAULT '{}'::jsonb,
    read_role TEXT NOT NULL DEFAULT 'auditor' CHECK (read_role IN ('auditor','analyst','dba')),
    created_by TEXT NOT NULL DEFAULT '',
    updated_by TEXT NOT NULL DEFAULT '',
    automatic_enabled_by TEXT NOT NULL DEFAULT '',
    consecutive_failures INTEGER NOT NULL DEFAULT 0,
    last_schedule_at TIMESTAMPTZ,                       -- the moment the calendar trigger was last evaluated (past moments are not replayed)
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS agent_settings (
    id SMALLINT PRIMARY KEY DEFAULT 0 CHECK (id = 0),
    paused BOOLEAN NOT NULL DEFAULT FALSE,              -- "Pause all" (together with automations)
    paused_by TEXT NOT NULL DEFAULT '',
    paused_at TIMESTAMPTZ,
    last_tick_at TIMESTAMPTZ                            -- loop round request (database clock; a single node per round in a cluster)
);
INSERT INTO agent_settings (id) VALUES (0) ON CONFLICT (id) DO NOTHING;

CREATE TABLE IF NOT EXISTS agent_runs (
    id BIGSERIAL PRIMARY KEY,
    agent_id BIGINT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    trigger TEXT NOT NULL CHECK (trigger IN ('alert_opened','schedule','manual')),
    trigger_ref TEXT NOT NULL DEFAULT '',               -- alert id (alert_opened) or the calendar moment
    attempt SMALLINT NOT NULL DEFAULT 1,                -- an alert run interrupted by a restart is re-queued once (2)
    mode TEXT NOT NULL CHECK (mode IN ('preview','approval','automatic')),
    status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','done','failed','cancelled','skipped_budget','skipped_paused')),
    node TEXT NOT NULL DEFAULT '',
    actor TEXT NOT NULL DEFAULT '',
    queued_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    heartbeat_at TIMESTAMPTZ,
    cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
    steps INTEGER NOT NULL DEFAULT 0,
    tool_calls INTEGER NOT NULL DEFAULT 0,
    input_tokens INTEGER NOT NULL DEFAULT 0,
    output_tokens INTEGER NOT NULL DEFAULT 0,
    proposals INTEGER NOT NULL DEFAULT 0,
    summary TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_agent_runs_agent ON agent_runs (agent_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_agent_runs_status ON agent_runs (status) WHERE status IN ('queued','running');
-- A single run for the same agent + the same alert (per attempt): an alert update does not re-queue.
CREATE UNIQUE INDEX IF NOT EXISTS uq_agent_runs_alert ON agent_runs (agent_id, trigger_ref, attempt) WHERE trigger = 'alert_opened';

CREATE TABLE IF NOT EXISTS agent_run_steps (
    run_id BIGINT NOT NULL REFERENCES agent_runs(id) ON DELETE CASCADE,
    n INTEGER NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('model','tool','proposal','note')),
    tool TEXT NOT NULL DEFAULT '',
    args JSONB NOT NULL DEFAULT '{}'::jsonb,            -- MASKED
    result TEXT NOT NULL DEFAULT '',                    -- MASKED, at most 4000 characters
    tokens INTEGER NOT NULL DEFAULT 0,
    ms INTEGER NOT NULL DEFAULT 0,
    proposal_id BIGINT,
    PRIMARY KEY (run_id, n)
);

CREATE TABLE IF NOT EXISTS alert_ai_notes (
    id BIGSERIAL PRIMARY KEY,
    alert_id BIGINT NOT NULL,
    run_id BIGINT NOT NULL REFERENCES agent_runs(id) ON DELETE CASCADE,
    agent_key TEXT NOT NULL DEFAULT '',
    text_tr TEXT NOT NULL DEFAULT '',
    text_en TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_alert_ai_notes_alert ON alert_ai_notes (alert_id, id DESC);

-- Agent proposals: which run of which agent proposed (the approving person applies; the agent never approves).
ALTER TABLE ai_change_proposals ADD COLUMN IF NOT EXISTS agent_run_id BIGINT;
ALTER TABLE ai_change_proposals ADD COLUMN IF NOT EXISTS agent_key TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS ai_change_proposals_agent_idx ON ai_change_proposals (status, expires_at) WHERE via = 'agent';

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON agents, agent_settings, agent_runs, agent_run_steps, alert_ai_notes TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE agents_id_seq, agent_runs_id_seq, alert_ai_notes_id_seq TO qubesight_app;
    END IF;
END $$;
