-- QubeSight (092): CloudWatch Logs history import (docs/CLOUDWATCH_HISTORY_IMPORT.md). OLD events before the live reader's first cursor are read by a separate,
-- silent background job: one row per log group, its own lease, its own cursor. The live reader's cursor (metadata_checkpoints),
-- look-back field and 14-day limit do not change. It only adds.

-- The first moment covered by the live reader (first cursor - overlap, ms): the history's upper bound is taken from here (no overlap, no gap). The live reader writes it once when it first
-- creates its cursor; it stays NULL on integrations created before 2.0.139 (the history job derives it from the first row in ClickHouse).
ALTER TABLE cloudwatch_logs_group_state ADD COLUMN IF NOT EXISTS live_start_ms BIGINT;

-- Integration-level "all groups" request: NULL = no request; 0 = everything the log group still holds; > 0 = from this moment (ms) on.
-- Groups found later by prefix also get a history row with this request.
ALTER TABLE cloudwatch_logs_integrations ADD COLUMN IF NOT EXISTS history_from_ms BIGINT;
ALTER TABLE cloudwatch_logs_integrations ADD COLUMN IF NOT EXISTS history_requested_by TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS cloudwatch_logs_history (
    integration_id TEXT NOT NULL,
    log_group TEXT NOT NULL,
    -- pending | running | paused_disk | paused_license | stopped | done | error
    state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'running', 'paused_disk', 'paused_license', 'stopped', 'done', 'error')),
    -- the oldest moment requested (ms; 0 = everything the log group holds)
    from_ms BIGINT NOT NULL DEFAULT 0 CHECK (from_ms >= 0),
    -- upper bound (ms, exclusive): the first moment covered by the live reader; fixed once on the first run (0 = not yet determined)
    to_ms BIGINT NOT NULL DEFAULT 0 CHECK (to_ms >= 0),
    -- [cursor_ms, to_ms) imported; the cursor goes DOWN day by day (at most one day is re-read)
    cursor_ms BIGINT NOT NULL DEFAULT 0 CHECK (cursor_ms >= 0),
    -- effective lower bound (the greater of the requested one, the group's creation time, the AWS retention period and the product retention period) and why it was clipped
    effective_from_ms BIGINT NOT NULL DEFAULT 0,
    clamp_reason TEXT NOT NULL DEFAULT '',
    events_stored BIGINT NOT NULL DEFAULT 0,
    events_seen BIGINT NOT NULL DEFAULT 0,
    bytes_read BIGINT NOT NULL DEFAULT 0,
    unparsed BIGINT NOT NULL DEFAULT 0,
    requested_by TEXT NOT NULL DEFAULT '',
    requested_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    started_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ,
    -- pause (disk / disk guard / restore): since when, the last measured usage, the reason ('disk' | 'guard' | 'restore')
    pause_since TIMESTAMPTZ,
    pause_percent DOUBLE PRECISION NOT NULL DEFAULT 0,
    pause_reason TEXT NOT NULL DEFAULT '',
    -- wait stage while running ('' | 'archive' = waiting for cold tier transfer | 'live' = giving way to the live reader)
    stage TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    -- the reading node
    owner TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (integration_id, log_group)
);

CREATE INDEX IF NOT EXISTS cloudwatch_logs_history_state_idx ON cloudwatch_logs_history (state);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON cloudwatch_logs_history TO qubesight_app;
    END IF;
END $$;
