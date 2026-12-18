-- QubeSight Metadata Schema — Offline Licenses Migration (002)

CREATE TABLE IF NOT EXISTS metadata_licenses (
    license_id VARCHAR(64) PRIMARY KEY,
    customer_id VARCHAR(128) NOT NULL,
    edition VARCHAR(64) NOT NULL DEFAULT 'enterprise',
    raw_token TEXT NOT NULL,
    claims_json JSONB NOT NULL,
    is_active BOOLEAN NOT NULL DEFAULT true,
    issued_at TIMESTAMPTZ NOT NULL,
    not_before TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS metadata_license_audit (
    id VARCHAR(64) PRIMARY KEY,
    license_id VARCHAR(64) NOT NULL,
    action VARCHAR(64) NOT NULL,
    actor VARCHAR(128) NOT NULL DEFAULT 'system',
    details TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS metadata_system_clock (
    clock_key VARCHAR(64) PRIMARY KEY,
    last_seen_time TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
