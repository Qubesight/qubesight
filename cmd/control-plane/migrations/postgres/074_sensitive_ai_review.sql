-- 2.0.100: Hassas Veri → Asistan analizi (Enterprise, yetenek sensitive_ai_review).
-- The assistant reviews discovered sensitive data findings (active scan + discovery from logs): a confidence percentage, a decision and a short
-- justification for each finding. Thousands of findings are processed in bulk in the background; the work list is frozen at the start of the run (sens_ai_run_items), so after a restart or
-- a cluster transition it continues with the remaining items. Sample values are NOT stored (only the model's justification and in which mode it was sent).
-- Settings are in system_settings (key sensitive_ai_review).

CREATE TABLE IF NOT EXISTS sens_ai_runs (
    id BIGSERIAL PRIMARY KEY,
    status VARCHAR(12) NOT NULL DEFAULT 'queued',     -- queued | running | done | cancelled | failed
    scope JSONB NOT NULL DEFAULT '{}'::jsonb,          -- {kind: all|unreviewed|selected, filters…}
    engine VARCHAR(12) NOT NULL DEFAULT 'local',       -- local | active (requested; the one that actually answered is in verdict per item)
    sample_mode VARCHAR(8) NOT NULL DEFAULT 'shape',   -- effective mode: none | shape | raw (the most restrictive of the setting and the provider policy)
    provider VARCHAR(160) NOT NULL DEFAULT '',          -- external provider name (engine=active)
    policy VARCHAR(8) NOT NULL DEFAULT '',              -- the external provider's data policy: open | smart | strict
    lang VARCHAR(4) NOT NULL DEFAULT 'tr',
    total INT NOT NULL DEFAULT 0,
    done INT NOT NULL DEFAULT 0,
    failed INT NOT NULL DEFAULT 0,
    external_calls INT NOT NULL DEFAULT 0,
    local_calls INT NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT '',
    created_by VARCHAR(255) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    cancel_requested BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE INDEX IF NOT EXISTS idx_sens_ai_runs_status ON sens_ai_runs (status, id);

CREATE TABLE IF NOT EXISTS sens_ai_run_items (
    run_id BIGINT NOT NULL REFERENCES sens_ai_runs(id) ON DELETE CASCADE,
    seq INT NOT NULL,
    source VARCHAR(8) NOT NULL,
    db_name VARCHAR(255) NOT NULL DEFAULT '',
    object VARCHAR(255) NOT NULL,
    column_name VARCHAR(255) NOT NULL,
    rule_id VARCHAR(64) NOT NULL,
    status VARCHAR(8) NOT NULL DEFAULT 'pending',     -- pending | done | failed | skipped
    PRIMARY KEY (run_id, seq)
);
CREATE INDEX IF NOT EXISTS idx_sens_ai_run_items_pending ON sens_ai_run_items (run_id, status, seq);

CREATE TABLE IF NOT EXISTS sens_ai_verdicts (
    source VARCHAR(8) NOT NULL,
    db_name VARCHAR(255) NOT NULL DEFAULT '',
    object VARCHAR(255) NOT NULL,
    column_name VARCHAR(255) NOT NULL,
    rule_id VARCHAR(64) NOT NULL,
    confidence INT NOT NULL DEFAULT 0,                -- 0-100: confidence that the column really carries data of this class
    verdict VARCHAR(8) NOT NULL DEFAULT 'review',     -- correct | review | wrong (bucket by confidence)
    suggested_label VARCHAR(16) NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    engine VARCHAR(12) NOT NULL DEFAULT 'local',      -- answered by: local | external
    model VARCHAR(160) NOT NULL DEFAULT '',
    sample_mode VARCHAR(8) NOT NULL DEFAULT 'none',   -- what went to the model for this decision: none | shape | raw
    run_id BIGINT NOT NULL DEFAULT 0,                 -- 0: tek bulgu (Asistana sor)
    reviewed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    decision VARCHAR(16) NOT NULL DEFAULT '',          -- user decision: '' | confirmed | false_positive
    decided_by VARCHAR(255) NOT NULL DEFAULT '',
    decided_at TIMESTAMPTZ,
    PRIMARY KEY (source, db_name, object, column_name, rule_id)
);
CREATE INDEX IF NOT EXISTS idx_sens_ai_verdicts_bucket ON sens_ai_verdicts (verdict, confidence);
