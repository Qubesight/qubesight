-- QubeSight (034): Guardium archive (restore) environments and per-device SNMP credentials are moved to PostgreSQL. All settings
-- are in PostgreSQL; ClickHouse holds only the incoming data. Secret fields are encrypted with the application key (AES-256-GCM).
-- On existing installations the records in ClickHouse are transferred once at control-plane start. It only adds.

CREATE TABLE IF NOT EXISTS guardium_restore_envs (
    env_id TEXT PRIMARY KEY,
    name TEXT NOT NULL DEFAULT '',
    source_type TEXT NOT NULL DEFAULT 'ssh',
    archive_host TEXT NOT NULL DEFAULT '',
    archive_port INTEGER NOT NULL DEFAULT 22,
    ssh_user TEXT NOT NULL DEFAULT '',
    ssh_password_enc TEXT NOT NULL DEFAULT '',
    archive_path TEXT NOT NULL DEFAULT '',
    shared_secret_enc TEXT NOT NULL DEFAULT '',
    smb_share TEXT NOT NULL DEFAULT '',
    smb_domain TEXT NOT NULL DEFAULT '',
    auto_restore_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    auto_restore_hour SMALLINT NOT NULL DEFAULT 3,
    last_auto_restore_date DATE NOT NULL DEFAULT '1970-01-01',
    linked_cm TEXT NOT NULL DEFAULT '',
    shared_secrets_enc TEXT NOT NULL DEFAULT '',
    active_secret_enc TEXT NOT NULL DEFAULT '',
    archive_paths TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS guardium_snmp_device_communities (
    cm_ip TEXT NOT NULL,
    ip TEXT NOT NULL,
    community_enc TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (cm_ip, ip)
);

CREATE TABLE IF NOT EXISTS guardium_snmp_device_v3_credentials (
    cm_ip TEXT NOT NULL,
    ip TEXT NOT NULL,
    user_name TEXT NOT NULL DEFAULT '',
    auth_proto TEXT NOT NULL DEFAULT 'SHA',
    auth_pass_enc TEXT NOT NULL DEFAULT '',
    priv_proto TEXT NOT NULL DEFAULT 'AES',
    priv_pass_enc TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (cm_ip, ip)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON guardium_restore_envs TO qubesight_app;
        GRANT SELECT, INSERT, UPDATE, DELETE ON guardium_snmp_device_communities TO qubesight_app;
        GRANT SELECT, INSERT, UPDATE, DELETE ON guardium_snmp_device_v3_credentials TO qubesight_app;
    END IF;
END $$;
