-- 2.0.124: AI jobs (long-running requests on the local model). A job = request + state + result. The result is the response of the endpoint that started the job
-- (HTTP status + body); the job runs on one node, polling and cancel can also come from another node (the state is in PostgreSQL; the running node
-- refreshes updated_at every ~3 s, a running job not refreshed for 45 s counts as "node lost"). It is deleted after a day.
-- state: queued | waking | running | done | failed | cancelled. cancel_requested / rule_requested: requests coming from another node.
CREATE TABLE IF NOT EXISTS ai_jobs (
    id TEXT PRIMARY KEY,
    owner TEXT NOT NULL,
    kind TEXT NOT NULL,
    ref TEXT NOT NULL DEFAULT '',
    node TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT 'running',
    local BOOLEAN NOT NULL DEFAULT FALSE,
    queue_pos INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    started_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ,
    cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
    rule_requested BOOLEAN NOT NULL DEFAULT FALSE,
    http_status INTEGER NOT NULL DEFAULT 0,
    result JSONB,
    error TEXT NOT NULL DEFAULT '',
    error_en TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS ai_jobs_owner_idx ON ai_jobs (owner, created_at DESC);
CREATE INDEX IF NOT EXISTS ai_jobs_created_idx ON ai_jobs (created_at);

-- Compliance report run: a "finish with a rule-based summary" request while waiting for the local model in the executive summary (can also come from another node; the run loop reads it).
ALTER TABLE compliance_runs ADD COLUMN IF NOT EXISTS rule_requested BOOLEAN NOT NULL DEFAULT FALSE;
