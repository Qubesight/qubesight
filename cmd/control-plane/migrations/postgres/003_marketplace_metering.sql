-- QubeSight Metadata Schema — Marketplace Metering Outbox Migration (003)

CREATE TABLE IF NOT EXISTS metadata_marketplace_metering (
    record_id VARCHAR(128) PRIMARY KEY,
    provider VARCHAR(64) NOT NULL,
    subscription_id VARCHAR(128) NOT NULL,
    dimension VARCHAR(64) NOT NULL DEFAULT 'monitored_databases',
    quantity INTEGER NOT NULL,
    record_timestamp TIMESTAMPTZ NOT NULL,
    delivered BOOLEAN NOT NULL DEFAULT false,
    delivered_at TIMESTAMPTZ,
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_marketplace_metering_undelivered ON metadata_marketplace_metering(delivered, attempts);
