-- QubeSight (060): automatic update channel (Enterprise auto_update; docs/UPDATES.md). It only adds.
-- update_channel_settings: the administrator's settings (single row). The proxy password is stored encrypted with the server key (secrets.Encrypt).
-- update_channel_state:    the checker's machine state (the sequence number and digest of the last accepted manifest - rollback protection -,
-- the selected version, download and application state, the number of automatic attempts per version).
-- update_channel_events:   channel history (check errors, new version, download, application, settings change; the newest 500 rows).
-- Default policy: "auto" on a new installation (03:00 night maintenance window), "notify" on an existing installation (nothing is applied by itself until the
-- administrator chooses explicitly). The distinction: if one of the earlier migrations was applied more than an hour ago the installation is old.
CREATE TABLE IF NOT EXISTS update_channel_settings (
    id SMALLINT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    policy TEXT NOT NULL DEFAULT 'notify' CHECK (policy IN ('off', 'notify', 'download', 'auto')),
    base_url TEXT NOT NULL DEFAULT 'https://updates.qubesight.io',
    channel TEXT NOT NULL DEFAULT 'stable',
    check_interval_minutes INT NOT NULL DEFAULT 360,
    window_days TEXT NOT NULL DEFAULT 'mon,tue,wed,thu,fri,sat,sun',
    window_start TEXT NOT NULL DEFAULT '03:00',
    window_minutes INT NOT NULL DEFAULT 120,
    pinned_version TEXT NOT NULL DEFAULT '',
    skipped_versions JSONB NOT NULL DEFAULT '[]',
    proxy_url TEXT NOT NULL DEFAULT '',
    proxy_username TEXT NOT NULL DEFAULT '',
    proxy_password_enc TEXT NOT NULL DEFAULT '',
    ca_pem TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ,
    updated_by TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS update_channel_state (
    id SMALLINT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    state JSONB NOT NULL DEFAULT '{}',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS update_channel_events (
    id BIGSERIAL PRIMARY KEY,
    at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    kind TEXT NOT NULL,
    version TEXT NOT NULL DEFAULT '',
    outcome TEXT NOT NULL DEFAULT 'info',
    message TEXT NOT NULL DEFAULT '',
    message_en TEXT NOT NULL DEFAULT '',
    actor TEXT NOT NULL DEFAULT 'system'
);
CREATE INDEX IF NOT EXISTS idx_update_channel_events_at ON update_channel_events (at DESC);

INSERT INTO update_channel_settings (id, policy)
SELECT 1, CASE WHEN EXISTS (SELECT 1 FROM schema_migrations WHERE version < 60 AND applied_at < NOW() - INTERVAL '1 hour') THEN 'notify' ELSE 'auto' END
ON CONFLICT (id) DO NOTHING;
