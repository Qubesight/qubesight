-- QubeSight Assurance Core (012): self-audit trail (tamper-evident), notification outbox, alert engine.

-- Signing keys (Ed25519). The private key is stored encrypted with AES-GCM; the public key is shared with the auditor.
CREATE TABLE IF NOT EXISTS assurance_keys (
    key_id VARCHAR(32) PRIMARY KEY,
    algorithm VARCHAR(16) NOT NULL DEFAULT 'ed25519',
    public_pem TEXT NOT NULL,
    private_enc TEXT NOT NULL,
    status VARCHAR(16) NOT NULL DEFAULT 'active',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    retired_at TIMESTAMPTZ
);

-- Self-audit: append-only, hash chain + Ed25519 signature.
CREATE TABLE IF NOT EXISTS audit_events (
    seq BIGSERIAL PRIMARY KEY,
    event_id VARCHAR(36) NOT NULL UNIQUE,
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    category VARCHAR(32) NOT NULL,
    action VARCHAR(64) NOT NULL,
    outcome VARCHAR(16) NOT NULL DEFAULT 'success',
    severity VARCHAR(16) NOT NULL DEFAULT 'info',
    actor VARCHAR(128) NOT NULL DEFAULT '',
    actor_role VARCHAR(64) NOT NULL DEFAULT '',
    auth_method VARCHAR(32) NOT NULL DEFAULT '',
    source_ip VARCHAR(64) NOT NULL DEFAULT '',
    user_agent VARCHAR(255) NOT NULL DEFAULT '',
    target_type VARCHAR(64) NOT NULL DEFAULT '',
    target_id VARCHAR(255) NOT NULL DEFAULT '',
    http_method VARCHAR(8) NOT NULL DEFAULT '',
    http_path VARCHAR(255) NOT NULL DEFAULT '',
    http_status INT NOT NULL DEFAULT 0,
    request_id VARCHAR(64) NOT NULL DEFAULT '',
    details JSONB NOT NULL DEFAULT '{}'::jsonb,
    prev_hash CHAR(64) NOT NULL,
    row_hash CHAR(64) NOT NULL,
    signature TEXT NOT NULL DEFAULT '',
    key_id VARCHAR(32) NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_audit_events_time ON audit_events (occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_audit_events_cat ON audit_events (category, action, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_audit_events_actor ON audit_events (actor, occurred_at DESC);

CREATE OR REPLACE FUNCTION audit_events_append_only() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'audit_events is append-only (% blocked)', TG_OP USING ERRCODE = 'insufficient_privilege';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_audit_events_no_update_delete ON audit_events;
CREATE TRIGGER trg_audit_events_no_update_delete BEFORE UPDATE OR DELETE ON audit_events
    FOR EACH ROW EXECUTE FUNCTION audit_events_append_only();
DROP TRIGGER IF EXISTS trg_audit_events_no_truncate ON audit_events;
CREATE TRIGGER trg_audit_events_no_truncate BEFORE TRUNCATE ON audit_events
    FOR EACH STATEMENT EXECUTE FUNCTION audit_events_append_only();

-- Notification channels (SMTP, syslog, webhook, Slack, Teams, PagerDuty).
CREATE TABLE IF NOT EXISTS notification_channels (
    id VARCHAR(64) PRIMARY KEY,
    name VARCHAR(128) NOT NULL UNIQUE,
    type VARCHAR(16) NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    config JSONB NOT NULL DEFAULT '{}'::jsonb,
    secret_enc TEXT NOT NULL DEFAULT '',
    min_severity VARCHAR(16) NOT NULL DEFAULT 'info',
    categories JSONB NOT NULL DEFAULT '[]'::jsonb,
    audit_forward BOOLEAN NOT NULL DEFAULT FALSE,
    audit_categories JSONB NOT NULL DEFAULT '[]'::jsonb,
    include_sql BOOLEAN NOT NULL DEFAULT FALSE,
    rate_limit_per_min INT NOT NULL DEFAULT 60,
    last_test_at TIMESTAMPTZ,
    last_test_ok BOOLEAN,
    last_test_error TEXT NOT NULL DEFAULT '',
    created_by VARCHAR(128) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS notification_forward_state (
    channel_id VARCHAR(64) PRIMARY KEY REFERENCES notification_channels(id) ON DELETE CASCADE,
    last_seq BIGINT NOT NULL DEFAULT 0,
    sent_count BIGINT NOT NULL DEFAULT 0,
    failed_count BIGINT NOT NULL DEFAULT 0,
    last_sent_at TIMESTAMPTZ,
    last_error TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Persistent delivery queue (preserved across restarts): retry/backoff/dead-letter.
CREATE TABLE IF NOT EXISTS notification_outbox (
    id BIGSERIAL PRIMARY KEY,
    channel_id VARCHAR(64) NOT NULL REFERENCES notification_channels(id) ON DELETE CASCADE,
    kind VARCHAR(16) NOT NULL,
    ref VARCHAR(128) NOT NULL DEFAULT '',
    dedupe_key VARCHAR(200) NOT NULL DEFAULT '',
    severity VARCHAR(16) NOT NULL DEFAULT 'info',
    payload JSONB NOT NULL,
    status VARCHAR(12) NOT NULL DEFAULT 'pending',
    attempts INT NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_error TEXT NOT NULL DEFAULT '',
    payload_sha256 VARCHAR(64) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    sent_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_outbox_due ON notification_outbox (status, next_attempt_at);
CREATE INDEX IF NOT EXISTS idx_outbox_channel ON notification_outbox (channel_id, created_at DESC);

CREATE TABLE IF NOT EXISTS notification_attempts (
    id BIGSERIAL PRIMARY KEY,
    outbox_id BIGINT NOT NULL REFERENCES notification_outbox(id) ON DELETE CASCADE,
    channel_id VARCHAR(64) NOT NULL,
    attempted_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ok BOOLEAN NOT NULL,
    error TEXT NOT NULL DEFAULT '',
    duration_ms INT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_attempts_outbox ON notification_attempts (outbox_id, attempted_at);

-- Alert rules and alerts.
CREATE TABLE IF NOT EXISTS alert_rules (
    id VARCHAR(64) PRIMARY KEY,
    name VARCHAR(160) NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    category VARCHAR(32) NOT NULL,
    kind VARCHAR(48) NOT NULL,
    params JSONB NOT NULL DEFAULT '{}'::jsonb,
    severity VARCHAR(16) NOT NULL DEFAULT 'high',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    built_in BOOLEAN NOT NULL DEFAULT FALSE,
    channel_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
    dedupe_minutes INT NOT NULL DEFAULT 60,
    renotify_minutes INT NOT NULL DEFAULT 240,
    max_alerts_per_cycle INT NOT NULL DEFAULT 20,
    regulations JSONB NOT NULL DEFAULT '[]'::jsonb,
    enabled_at TIMESTAMPTZ,
    created_by VARCHAR(128) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS alert_rule_state (
    rule_id VARCHAR(64) PRIMARY KEY REFERENCES alert_rules(id) ON DELETE CASCADE,
    watermark BIGINT NOT NULL DEFAULT 0,
    last_run_at TIMESTAMPTZ,
    last_ok BOOLEAN,
    last_error TEXT NOT NULL DEFAULT '',
    last_matches INT NOT NULL DEFAULT 0,
    total_matches BIGINT NOT NULL DEFAULT 0,
    total_alerts BIGINT NOT NULL DEFAULT 0,
    last_alert_at TIMESTAMPTZ,
    last_duration_ms INT NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS alerts (
    id BIGSERIAL PRIMARY KEY,
    rule_id VARCHAR(64) NOT NULL,
    rule_name VARCHAR(160) NOT NULL DEFAULT '',
    category VARCHAR(32) NOT NULL DEFAULT '',
    fingerprint VARCHAR(240) NOT NULL,
    severity VARCHAR(16) NOT NULL,
    title VARCHAR(255) NOT NULL,
    summary TEXT NOT NULL DEFAULT '',
    evidence JSONB NOT NULL DEFAULT '{}'::jsonb,
    event_count BIGINT NOT NULL DEFAULT 1,
    status VARCHAR(16) NOT NULL DEFAULT 'open',
    first_seen TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_seen TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ack_by VARCHAR(128) NOT NULL DEFAULT '',
    ack_at TIMESTAMPTZ,
    ack_note TEXT NOT NULL DEFAULT '',
    resolved_by VARCHAR(128) NOT NULL DEFAULT '',
    resolved_at TIMESTAMPTZ,
    resolution VARCHAR(16) NOT NULL DEFAULT '',
    last_notified_at TIMESTAMPTZ,
    notify_count INT NOT NULL DEFAULT 0,
    test BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE INDEX IF NOT EXISTS idx_alerts_status ON alerts (status, last_seen DESC);
CREATE INDEX IF NOT EXISTS idx_alerts_rule ON alerts (rule_id, last_seen DESC);
CREATE UNIQUE INDEX IF NOT EXISTS uq_alerts_open_fp ON alerts (rule_id, fingerprint) WHERE status IN ('open', 'acknowledged');

-- The runtime role can only SELECT/INSERT on audit_events (no UPDATE/DELETE/TRUNCATE).
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        REVOKE UPDATE, DELETE, TRUNCATE ON audit_events FROM qubesight_app;
        GRANT SELECT, INSERT ON audit_events TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE audit_events_seq_seq TO qubesight_app;
    END IF;
END
$$;
