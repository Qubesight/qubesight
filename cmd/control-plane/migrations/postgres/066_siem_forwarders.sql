-- QubeSight (066): continuous forwarding of database activity events (global_db_activity_logs) to an external SIEM.
-- siem_forwarders: the target (Splunk HEC or syslog TCP/TLS), scope, rate limit and lossless delivery cursor.
-- The cursor (cursor_at, cursor_log_id): the last event read from ClickHouse in (received_at, log_id) order and successfully sent to the target.
-- If delivery fails the cursor does not advance; on restart it continues from where it left off. The secret value (HEC token) is stored in secret_enc
-- (secrets.Encrypt) and does not come back from the API.
CREATE TABLE IF NOT EXISTS siem_forwarders (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    kind TEXT NOT NULL,                              -- splunk_hec | syslog
    config JSONB NOT NULL DEFAULT '{}'::jsonb,       -- target-specific settings (URL, index, TLS, syslog address/format ...)
    secret_enc TEXT NOT NULL DEFAULT '',             -- HEC token (encrypted)
    scope JSONB NOT NULL DEFAULT '{}'::jsonb,        -- hangi olaylar gider
    rate_limit_eps INTEGER NOT NULL DEFAULT 2000,
    batch_size INTEGER NOT NULL DEFAULT 500,
    cursor_at TEXT NOT NULL DEFAULT '',              -- 'YYYY-MM-DD HH:MM:SS.mmm' (UTC, ClickHouse DateTime64(3))
    cursor_log_id TEXT NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
    sent_total BIGINT NOT NULL DEFAULT 0,
    last_sent_at TIMESTAMPTZ,
    last_error TEXT NOT NULL DEFAULT '',
    last_error_at TIMESTAMPTZ,
    created_by TEXT NOT NULL DEFAULT '',
    updated_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON siem_forwarders TO qubesight_app;
    END IF;
END $$;
