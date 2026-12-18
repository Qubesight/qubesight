-- 2.0.139: Flows (chained automations; docs/ORCHESTRATION_AGENTS.md "Flows"). A flow = one trigger + zero or more agent steps + a SINGLE final condition step
-- (of the branches the first match wins; each branch's result is an action and a mode). The rule/agent tables do not change; flows use their own tables.
-- Reads are done with the flow's background identity (system:flow:<key>) and a read-only call; results become, by mode, a preview / a proposal for a person's approval
-- (ai_change_proposals.via = 'flow') / (only for allow-listed actions, after a preview + administrator approval) an application without a person.
-- Step outputs are stored only MASKED. This file is NOT CHANGED once it has gone out on the release channel.

CREATE TABLE IF NOT EXISTS flows (
    id BIGSERIAL PRIMARY KEY,
    key TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    name_en TEXT NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    definition JSONB NOT NULL,
    definition_version INTEGER NOT NULL DEFAULT 1,
    automatic_enabled_by TEXT NOT NULL DEFAULT '',        -- the administrator who opened the automatic branch (cleared when the definition changes)
    automatic_enabled_at TIMESTAMPTZ,
    definition_changed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), -- the last moment the definition changed (enabling / automatic approval does not change this)
    last_preview_ok_at TIMESTAMPTZ,                       -- an error-free, administrator-started preview that finished AFTER the definition's latest state (the condition of automatic mode)
    preview_branches JSONB NOT NULL DEFAULT '[]'::jsonb,  -- branch numbers that MATCHED in those previews: a branch can be made automatic only if it matched itself (reset when the definition changes)
    consecutive_failures INTEGER NOT NULL DEFAULT 0,
    created_by TEXT NOT NULL DEFAULT '',
    updated_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS flow_runs (
    id BIGSERIAL PRIMARY KEY,
    flow_id BIGINT NOT NULL REFERENCES flows(id) ON DELETE CASCADE,
    trigger_type TEXT NOT NULL,                           -- sensitive_fp_queued | ticket_replied | alert_opened | schedule | manual
    trigger_ref TEXT NOT NULL DEFAULT '',                 -- deduplication key (finding key digest + review moment, message no, alert no, calendar moment, manual: one-off)
    trigger_data JSONB NOT NULL DEFAULT '{}'::jsonb,      -- trigger fields the conditions read (not masked: metadata such as column name/rule no; no sample value)
    preview BOOLEAN NOT NULL DEFAULT FALSE,               -- preview run: all branches behave like a preview
    status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','done','failed','cancelled','skipped_budget','skipped_paused')),
    node TEXT NOT NULL DEFAULT '',
    actor TEXT NOT NULL DEFAULT '',
    queued_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    heartbeat_at TIMESTAMPTZ,
    cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
    actor_role TEXT NOT NULL DEFAULT '',                  -- the role of the one who started it manually / as a preview (automatic evidence counts only from an administrator preview)
    matched_branch INTEGER NOT NULL DEFAULT -1,           -- the branch the condition selected (-1: the condition was not reached)
    definition_version INTEGER NOT NULL DEFAULT 0,        -- the version of the definition when the run started (if it changed later it is not applied automatically)
    error TEXT NOT NULL DEFAULT '',
    input_tokens INTEGER NOT NULL DEFAULT 0,
    output_tokens INTEGER NOT NULL DEFAULT 0,
    summary TEXT NOT NULL DEFAULT '',
    UNIQUE (flow_id, trigger_type, trigger_ref)
);
CREATE INDEX IF NOT EXISTS idx_flow_runs_flow ON flow_runs (flow_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_flow_runs_status ON flow_runs (status) WHERE status IN ('queued','running');

CREATE TABLE IF NOT EXISTS flow_run_steps (
    run_id BIGINT NOT NULL REFERENCES flow_runs(id) ON DELETE CASCADE,
    n INTEGER NOT NULL,
    step_id TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL CHECK (kind IN ('agent','condition','result')),
    branch TEXT NOT NULL DEFAULT '',                      -- condition/result: the label of the matching branch
    action TEXT NOT NULL DEFAULT '',                      -- result: the action name
    mode TEXT NOT NULL DEFAULT '',                        -- result: the APPLIED mode (the safeguards may have lowered automatic to approval)
    status TEXT NOT NULL DEFAULT 'executed' CHECK (status IN ('applying','executed','previewed','proposed','skipped','failed','undone','unknown')),
    outputs JSONB NOT NULL DEFAULT '{}'::jsonb,           -- MASKED
    proposal_id BIGINT,
    undo JSONB,                                           -- revert record: NOT EXPOSED to the API; deleted when reverted, pruned after 30 days, at most 64 KB
    undone_by TEXT NOT NULL DEFAULT '',
    undone_at TIMESTAMPTZ,
    error TEXT NOT NULL DEFAULT '',
    ms INTEGER NOT NULL DEFAULT 0,
    input_tokens INTEGER NOT NULL DEFAULT 0,
    output_tokens INTEGER NOT NULL DEFAULT 0,
    model TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (run_id, n)
);
CREATE INDEX IF NOT EXISTS idx_flow_run_steps_auto ON flow_run_steps (run_id) WHERE mode = 'automatic';

-- The PERSISTENT source of the daily automatic action counter: the count does not drop even if run rows are pruned (written BEFORE applying; older than 48 hours is pruned).
CREATE TABLE IF NOT EXISTS flow_automatic_log (
    id BIGSERIAL PRIMARY KEY,
    flow_id BIGINT NOT NULL REFERENCES flows(id) ON DELETE CASCADE,
    run_id BIGINT NOT NULL,
    n INTEGER NOT NULL,
    at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_flow_automatic_log ON flow_automatic_log (flow_id, at DESC);

-- Trigger cursor (per trigger type): for sensitive_fp_queued (review moment, finding key); it advances AFTER the run rows are written.
CREATE TABLE IF NOT EXISTS flow_cursors (
    flow_id BIGINT NOT NULL REFERENCES flows(id) ON DELETE CASCADE,
    trigger_type TEXT NOT NULL,
    cursor JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (flow_id, trigger_type)
);

-- Loop round request in the cluster (database clock; the pattern of agent_settings.last_tick_at in agents). Pause is read from agent_settings.paused.
CREATE TABLE IF NOT EXISTS flow_settings (
    id SMALLINT PRIMARY KEY DEFAULT 0 CHECK (id = 0),
    last_tick_at TIMESTAMPTZ
);
INSERT INTO flow_settings (id) VALUES (0) ON CONFLICT (id) DO NOTHING;

-- Flow proposals: ai_change_proposals.via is not bound to a CHECK ('flow' is added), which flow run proposed (the approving person applies).
ALTER TABLE ai_change_proposals ADD COLUMN IF NOT EXISTS flow_run_id BIGINT;
ALTER TABLE ai_change_proposals ADD COLUMN IF NOT EXISTS flow_subject TEXT NOT NULL DEFAULT '';   -- flow + finding: the old pending proposal for the same finding is cancelled
CREATE INDEX IF NOT EXISTS ai_change_proposals_flow_idx ON ai_change_proposals (status, expires_at) WHERE via = 'flow';

-- Alert notes (alert_opened + write_alarm_note): the note comes from an agent run or from a flow run.
ALTER TABLE alert_ai_notes ALTER COLUMN run_id DROP NOT NULL;
ALTER TABLE alert_ai_notes ADD COLUMN IF NOT EXISTS flow_run_id BIGINT REFERENCES flow_runs(id) ON DELETE CASCADE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON flows, flow_runs, flow_run_steps, flow_cursors, flow_settings, flow_automatic_log TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE flows_id_seq, flow_runs_id_seq, flow_automatic_log_id_seq TO qubesight_app;
    END IF;
END $$;
