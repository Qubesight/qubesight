-- QubeSight (046): scheduled report delivery. A delivery runs a saved report with the given filters and schedule (every day / selected days of the
-- week / a day of the month, at a given time) and sends the result by e-mail as a CSV/PDF attachment or a time-limited download link.
-- The filters are the delivery's own copy: a change on the report screen does not change the delivery by itself.
-- It only adds (expand-only): the old version does not read these tables.
CREATE TABLE IF NOT EXISTS report_deliveries (
    id            BIGSERIAL PRIMARY KEY,
    name          TEXT        NOT NULL,
    report_name   TEXT        NOT NULL,
    params        JSONB       NOT NULL DEFAULT '[]'::jsonb, -- [{key, value}] report filters (the value can be in "op:operand" form)
    search        TEXT        NOT NULL DEFAULT '',
    columns       JSONB       NOT NULL DEFAULT '[]'::jsonb, -- if empty, all columns of the report
    sort_column   TEXT        NOT NULL DEFAULT 'time',
    sort_order    TEXT        NOT NULL DEFAULT 'DESC',
    window_kind   TEXT        NOT NULL,                     -- last_24h | last_7d | last_30d | previous_day | previous_week | previous_month
    schedule      JSONB       NOT NULL,                     -- {kind, weekdays, month_day, hour, minute}
    time_zone     TEXT        NOT NULL DEFAULT 'Europe/Istanbul',
    recipients    JSONB       NOT NULL DEFAULT '[]'::jsonb,
    formats       JSONB       NOT NULL DEFAULT '["csv"]'::jsonb, -- csv | pdf | link
    link_ttl_days INTEGER     NOT NULL DEFAULT 7,
    link_base_url TEXT        NOT NULL DEFAULT '',
    skip_empty    BOOLEAN     NOT NULL DEFAULT false,
    message       TEXT        NOT NULL DEFAULT '',
    enabled       BOOLEAN     NOT NULL DEFAULT true,
    created_by    TEXT        NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by    TEXT        NOT NULL DEFAULT '',
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    next_run_at   TIMESTAMPTZ,
    retry_count   INTEGER     NOT NULL DEFAULT 0,
    last_run_at   TIMESTAMPTZ,
    last_status   TEXT        NOT NULL DEFAULT '',
    last_error    TEXT        NOT NULL DEFAULT '',
    last_rows     BIGINT      NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_report_deliveries_due ON report_deliveries (next_run_at) WHERE enabled;

-- The record of each run (scheduled or "Send now").
CREATE TABLE IF NOT EXISTS report_delivery_runs (
    id            BIGSERIAL PRIMARY KEY,
    delivery_id   BIGINT      NOT NULL REFERENCES report_deliveries(id) ON DELETE CASCADE,
    trigger       TEXT        NOT NULL,                     -- schedule | manual
    triggered_by  TEXT        NOT NULL DEFAULT '',
    started_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at   TIMESTAMPTZ,
    status        TEXT        NOT NULL DEFAULT 'running',   -- running | sent | skipped_empty | failed
    window_from   TIMESTAMPTZ,
    window_to     TIMESTAMPTZ,
    row_count     BIGINT      NOT NULL DEFAULT 0,
    truncated     BOOLEAN     NOT NULL DEFAULT false,
    recipients    JSONB       NOT NULL DEFAULT '[]'::jsonb,
    files         JSONB       NOT NULL DEFAULT '[]'::jsonb, -- [{name, size, delivery: attachment|link}]
    error         TEXT        NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_report_delivery_runs_delivery ON report_delivery_runs (delivery_id, started_at DESC);

-- Download link files: gzip content and its expiry. The token in the link itself is not stored, its SHA-256 digest is stored;
-- to download, one must also be a user who is signed in to QubeSight and can access the reports.
CREATE TABLE IF NOT EXISTS report_delivery_files (
    token_hash     CHAR(64)    PRIMARY KEY,
    run_id         BIGINT      NOT NULL REFERENCES report_delivery_runs(id) ON DELETE CASCADE,
    delivery_id    BIGINT      NOT NULL,
    file_name      TEXT        NOT NULL,
    content_type   TEXT        NOT NULL,
    content_gz     BYTEA       NOT NULL,
    size_bytes     BIGINT      NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at     TIMESTAMPTZ NOT NULL,
    download_count INTEGER     NOT NULL DEFAULT 0,
    last_download_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_report_delivery_files_expiry ON report_delivery_files (expires_at);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON report_deliveries, report_delivery_runs, report_delivery_files TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE report_deliveries_id_seq, report_delivery_runs_id_seq TO qubesight_app;
    END IF;
END $$;
