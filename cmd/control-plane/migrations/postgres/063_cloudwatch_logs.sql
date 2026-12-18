-- QubeSight (063): AWS CloudWatch Logs direct read (without Kinesis and a subscription filter). Integration settings and per-log-group read
-- state. The read cursor (event time, ms) is in metadata_checkpoints (source_id = integration, stream_or_topic = 'cwl:<group>', partition = 'cursor');
-- cursor_ms here is for display only. Secret fields are encrypted with the application key (AES-256-GCM; re-encrypted on key rotation).
-- It only adds.

CREATE TABLE IF NOT EXISTS cloudwatch_logs_integrations (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    region TEXT NOT NULL,
    -- log group names or ARNs (e.g. /aws/rds/instance/orders/audit, arn:aws:logs:eu-central-1:123456789012:log-group:/aws/rds/...)
    log_groups TEXT[] NOT NULL DEFAULT '{}',
    -- optional prefix: groups that start with this prefix are found with DescribeLogGroups every 5 min and read (at most 200 groups)
    log_group_prefix TEXT NOT NULL DEFAULT '',
    access_key_enc TEXT NOT NULL DEFAULT '',
    secret_key_enc TEXT NOT NULL DEFAULT '',
    -- optional role to assume (cross-account read) and the external id the role's trust policy requires
    role_arn TEXT NOT NULL DEFAULT '',
    external_id TEXT NOT NULL DEFAULT '',
    -- how many minutes to go back on the first read (0 = from the moment of registration)
    start_lookback_minutes INTEGER NOT NULL DEFAULT 0 CHECK (start_lookback_minutes >= 0 AND start_lookback_minutes <= 20160),
    -- overlap window: late-arriving (old-timestamp) events are caught up to this far back
    overlap_seconds INTEGER NOT NULL DEFAULT 300 CHECK (overlap_seconds >= 60 AND overlap_seconds <= 86400),
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    status TEXT NOT NULL DEFAULT 'unknown',
    status_detail TEXT NOT NULL DEFAULT '',
    last_test_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Reader state per log group (written by the worker; totals are incremental).
CREATE TABLE IF NOT EXISTS cloudwatch_logs_group_state (
    integration_id TEXT NOT NULL,
    log_group TEXT NOT NULL,
    cursor_ms BIGINT NOT NULL DEFAULT 0,
    last_poll_at TIMESTAMPTZ,
    last_event_at TIMESTAMPTZ,
    events_total BIGINT NOT NULL DEFAULT 0,
    quarantined_total BIGINT NOT NULL DEFAULT 0,
    duplicates_total BIGINT NOT NULL DEFAULT 0,
    throttled_total BIGINT NOT NULL DEFAULT 0,
    pages_total BIGINT NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    reader TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (integration_id, log_group)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON cloudwatch_logs_integrations, cloudwatch_logs_group_state TO qubesight_app;
    END IF;
END $$;
