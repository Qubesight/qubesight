-- QubeSight Settings, Leases, Snapshots and Sync Jobs Schema (005)

CREATE TABLE IF NOT EXISTS system_settings (
    key VARCHAR(128) PRIMARY KEY,
    value JSONB NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS guardium_cm_settings (
    cm_ip VARCHAR(64) PRIMARY KEY,
    name VARCHAR(255) NOT NULL DEFAULT '',
    cli_username VARCHAR(128) NOT NULL DEFAULT '',
    api_token_enc TEXT NOT NULL DEFAULT '',
    status VARCHAR(64) NOT NULL DEFAULT 'unknown',
    status_detail TEXT NOT NULL DEFAULT '',
    client_id VARCHAR(128) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS smtp_settings (
    id INT PRIMARY KEY DEFAULT 0,
    listen_host VARCHAR(128) NOT NULL DEFAULT '0.0.0.0',
    listen_port INT NOT NULL DEFAULT 2525,
    public_host VARCHAR(255) NOT NULL DEFAULT '',
    alert_user VARCHAR(128) NOT NULL DEFAULT '',
    alert_user_email VARCHAR(255) NOT NULL DEFAULT '',
    return_path VARCHAR(255) NOT NULL DEFAULT '',
    message_template VARCHAR(64) NOT NULL DEFAULT 'LEEF',
    starttls VARCHAR(32) NOT NULL DEFAULT 'NONE',
    vector_addr VARCHAR(255) NOT NULL DEFAULT '',
    snmp_version VARCHAR(32) NOT NULL DEFAULT 'v2c',
    snmp_community VARCHAR(128) NOT NULL DEFAULT 'public',
    snmp_port INT NOT NULL DEFAULT 162,
    snmp_v3_user VARCHAR(128) NOT NULL DEFAULT '',
    snmp_v3_auth_proto VARCHAR(32) NOT NULL DEFAULT 'SHA',
    snmp_v3_priv_proto VARCHAR(32) NOT NULL DEFAULT 'AES',
    mail_password_enc TEXT NOT NULL DEFAULT '',
    snmp_v3_auth_password_enc TEXT NOT NULL DEFAULT '',
    snmp_v3_priv_password_enc TEXT NOT NULL DEFAULT '',
    applied_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS metadata_leases (
    id VARCHAR(64) PRIMARY KEY,
    target_type VARCHAR(64) NOT NULL,
    target_id VARCHAR(255) NOT NULL,
    owner VARCHAR(128) NOT NULL,
    acquired_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT uq_metadata_leases_target UNIQUE (target_type, target_id)
);
CREATE INDEX IF NOT EXISTS idx_leases_expires ON metadata_leases(expires_at);

CREATE TABLE IF NOT EXISTS guardium_snapshots (
    id VARCHAR(64) PRIMARY KEY,
    target_type VARCHAR(64) NOT NULL,
    target_id VARCHAR(255) NOT NULL,
    revision BIGINT NOT NULL,
    checksum VARCHAR(64) NOT NULL,
    content_json JSONB NOT NULL,
    created_by VARCHAR(128) NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_snapshots_rev UNIQUE (target_type, target_id, revision)
);
CREATE INDEX IF NOT EXISTS idx_snapshots_lookup ON guardium_snapshots(target_type, target_id, revision DESC);

CREATE TABLE IF NOT EXISTS guardium_sync_jobs (
    id VARCHAR(64) PRIMARY KEY,
    target_type VARCHAR(64) NOT NULL,
    target_id VARCHAR(255) NOT NULL,
    action VARCHAR(64) NOT NULL,
    actor VARCHAR(128) NOT NULL,
    status VARCHAR(32) NOT NULL DEFAULT 'running',
    success_count INT NOT NULL DEFAULT 0,
    fail_count INT NOT NULL DEFAULT 0,
    skipped_count INT NOT NULL DEFAULT 0,
    error_message TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    completed_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_sync_jobs_lookup ON guardium_sync_jobs(target_type, target_id, created_at DESC);

CREATE TABLE IF NOT EXISTS guardium_sync_job_items (
    id BIGSERIAL PRIMARY KEY,
    job_id VARCHAR(64) NOT NULL REFERENCES guardium_sync_jobs(id) ON DELETE CASCADE,
    key VARCHAR(255) NOT NULL,
    operation VARCHAR(32) NOT NULL,
    status VARCHAR(32) NOT NULL,
    error TEXT NOT NULL DEFAULT '',
    attempts INT NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_sync_job_items_job ON guardium_sync_job_items(job_id);

CREATE TABLE IF NOT EXISTS guardium_audit_logs (
    id VARCHAR(64) PRIMARY KEY,
    actor VARCHAR(128) NOT NULL,
    actor_role VARCHAR(64) NOT NULL,
    action VARCHAR(64) NOT NULL,
    target_type VARCHAR(64) NOT NULL,
    target_id VARCHAR(255) NOT NULL,
    before_json JSONB,
    after_json JSONB,
    status VARCHAR(32) NOT NULL,
    client_ip VARCHAR(64) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_guardium_audit_target ON guardium_audit_logs(target_type, target_id, created_at DESC);
