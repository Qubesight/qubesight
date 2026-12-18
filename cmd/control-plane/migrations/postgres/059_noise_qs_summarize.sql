-- QubeSight (059): Noise management - the QubeSight side "Summarise" (a screen shared with Guardium, Pipeline -> Noise management).
--
-- A suggestion (excessive activity / sudden burst) can now be ignored in Guardium, summarised in QubeSight, or both. While the QubeSight-side
-- rule is active the worker writes in full the first N rows of every minute for each pattern that matches the rule's tuple (and optionally its SQL pattern),
-- and collects the rest into a single summary row (event_count = number of folded events). Rule source: an approved suggestion, a manually created rule or,
-- (if chosen in settings) a time-limited rule opened automatically on a sudden burst. It only adds: the previous version does not know this table and these columns.

-- On which target(s) the suggestion is recommended to be applied and was applied (guardium | qubesight), and the link to the QubeSight rule.
ALTER TABLE guardium_ignore_proposals ADD COLUMN IF NOT EXISTS targets JSONB NOT NULL DEFAULT '["guardium"]'::jsonb;
ALTER TABLE guardium_ignore_proposals ADD COLUMN IF NOT EXISTS qs_rule_id BIGINT;

CREATE TABLE IF NOT EXISTS qs_noise_rules (
    id BIGSERIAL PRIMARY KEY,
    proposal_id VARCHAR(40),
    tuple JSONB NOT NULL,                                -- db_user, client_ip, source_program, server_ip, service_name (empty = wildcard)
    tuple_key VARCHAR(64) NOT NULL,
    sql_fp VARCHAR(16) NOT NULL DEFAULT '',              -- SQL pattern fingerprint (internal/noisefp); empty: all patterns of the tuple
    sql_pattern TEXT NOT NULL DEFAULT '',                -- normalised text of the pattern (for display)
    keep_per_minute INT NOT NULL DEFAULT 20,             -- rows written in full per minute per pattern (per worker)
    trigger VARCHAR(16) NOT NULL DEFAULT 'approval',     -- approval (suggestion approval) | manual (by hand) | auto (sudden burst, automatic)
    status VARCHAR(16) NOT NULL DEFAULT 'active',        -- active | ended | expired
    created_by VARCHAR(160) NOT NULL DEFAULT '',
    created_via VARCHAR(16) NOT NULL DEFAULT '',          -- ui | mail | mobile | system
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ,
    ended_at TIMESTAMPTZ,
    ended_by VARCHAR(160) NOT NULL DEFAULT '',
    end_reason VARCHAR(32) NOT NULL DEFAULT '',          -- manual | expired | burst_over | superseded
    note TEXT NOT NULL DEFAULT '',
    evidence JSONB NOT NULL DEFAULT '{}'::jsonb,
    alert_id BIGINT,
    last_seen_burst TIMESTAMPTZ                          -- automatic rule: the last moment the burst was seen (the quiet time is counted from here)
);
CREATE INDEX IF NOT EXISTS idx_qs_noise_rules_status ON qs_noise_rules (status, expires_at);
CREATE INDEX IF NOT EXISTS idx_qs_noise_rules_ended ON qs_noise_rules (ended_at);
-- A single active rule at a time for a tuple + pattern.
CREATE UNIQUE INDEX IF NOT EXISTS uq_qs_noise_rules_active ON qs_noise_rules (tuple_key, sql_fp) WHERE status = 'active';
