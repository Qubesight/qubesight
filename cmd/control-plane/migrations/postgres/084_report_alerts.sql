-- 2.0.124: Report alerts ("Alert on this"). A report's view (source, columns, filters, grouping) is stored as a SNAPSHOT; the alert runs the report
-- on the server with its own schedule and time window, compares the row count with a condition (empty / not empty / more than N / fewer than N)
-- and when the condition is met an alert in the "Report alert" category drops into the normal alert list. The run history is kept in a separate table.
-- All idempotent and additive; safe on a live HA cluster (new tables, old code does not see them).

CREATE TABLE IF NOT EXISTS report_alerts (
    id BIGSERIAL PRIMARY KEY,
    name VARCHAR(200) NOT NULL,
    report_name VARCHAR(255) NOT NULL,                        -- name of the report the snapshot was taken from
    source_report_id VARCHAR(128) NOT NULL DEFAULT '',        -- id of the saved report (for custom reports; empty for ready-made reports)
    definition JSONB,                                         -- snapshot of the report definition (custom report); NULL = ready-made report (in code)
    params JSONB NOT NULL DEFAULT '[]'::jsonb,                -- filters (key/value)
    search TEXT NOT NULL DEFAULT '',
    columns JSONB NOT NULL DEFAULT '[]'::jsonb,
    sort_column VARCHAR(128) NOT NULL DEFAULT 'time',
    sort_order VARCHAR(4) NOT NULL DEFAULT 'DESC',
    group_by VARCHAR(32) NOT NULL DEFAULT '',                 -- grouped report: what is counted is the number of groups
    window_spec JSONB NOT NULL DEFAULT '{}'::jsonb,           -- {kind, amount, unit}
    schedule_spec JSONB NOT NULL DEFAULT '{}'::jsonb,         -- {kind, every_minutes, weekdays, hour, minute}
    time_zone VARCHAR(64) NOT NULL DEFAULT 'Europe/Istanbul',
    condition VARCHAR(16) NOT NULL DEFAULT 'not_empty',       -- empty | not_empty | more_than | less_than
    threshold BIGINT NOT NULL DEFAULT 0,
    severity VARCHAR(16) NOT NULL DEFAULT 'high',
    channel_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
    mail_recipients JSONB NOT NULL DEFAULT '[]'::jsonb,
    sample_rows INTEGER NOT NULL DEFAULT 5,
    policy VARCHAR(16) NOT NULL DEFAULT 'state_change',       -- state_change | every_time
    fail_threshold INTEGER NOT NULL DEFAULT 3,                -- after this many consecutive failures a "could not be evaluated" alert
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    snooze_until TIMESTAMPTZ,
    created_by VARCHAR(255) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_by VARCHAR(255) NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    next_run_at TIMESTAMPTZ,
    lease_until TIMESTAMPTZ,                                  -- the lease of the running evaluation (a single node in a cluster; manual and scheduled runs together)
    last_run_at TIMESTAMPTZ,
    last_status VARCHAR(16) NOT NULL DEFAULT '',              -- '' | ok | failed
    last_state VARCHAR(16) NOT NULL DEFAULT '',               -- '' | clear | fired | steady | resolved | snoozed | quiet
    last_error TEXT NOT NULL DEFAULT '',
    last_count BIGINT NOT NULL DEFAULT 0,
    last_count_exact BOOLEAN NOT NULL DEFAULT TRUE,
    last_duration_ms INTEGER NOT NULL DEFAULT 0,
    last_window_to TIMESTAMPTZ,                               -- the window end of the previous SUCCESSFUL evaluation (the "since the previous run" window)
    firing BOOLEAN NOT NULL DEFAULT FALSE,                    -- the condition was met in the previous evaluation
    consecutive_failures INTEGER NOT NULL DEFAULT 0,
    retry_count INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS report_alerts_due_idx ON report_alerts (next_run_at) WHERE enabled;
CREATE INDEX IF NOT EXISTS report_alerts_report_idx ON report_alerts (report_name);

CREATE TABLE IF NOT EXISTS report_alert_runs (
    id BIGSERIAL PRIMARY KEY,
    alert_id BIGINT NOT NULL REFERENCES report_alerts(id) ON DELETE CASCADE,
    trigger VARCHAR(12) NOT NULL DEFAULT 'schedule',          -- schedule | manual
    triggered_by VARCHAR(255) NOT NULL DEFAULT 'system',
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ,
    status VARCHAR(12) NOT NULL DEFAULT 'running',            -- running | ok | failed
    window_from TIMESTAMPTZ,
    window_to TIMESTAMPTZ,
    row_count BIGINT NOT NULL DEFAULT 0,
    count_exact BOOLEAN NOT NULL DEFAULT TRUE,
    condition_met BOOLEAN NOT NULL DEFAULT FALSE,
    state VARCHAR(16) NOT NULL DEFAULT '',                    -- clear | fired | steady | resolved | snoozed | quiet | error
    alert_ref BIGINT,                                         -- the number of the alert that was opened/refreshed
    duration_ms INTEGER NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS report_alert_runs_alert_idx ON report_alert_runs (alert_id, started_at DESC);
