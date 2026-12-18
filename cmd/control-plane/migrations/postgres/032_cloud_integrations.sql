-- QubeSight (032): cloud ingest integrations (Azure Event Hubs / Kafka compatible, AWS Kinesis) are moved to PostgreSQL. All settings
-- are in PostgreSQL; ClickHouse holds only the events coming through these paths. Secret fields are encrypted with the application key (AES-256-GCM).
-- On existing installations the records in ClickHouse are transferred once at control-plane start. It only adds.

CREATE TABLE IF NOT EXISTS eventhub_integrations (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    bootstrap TEXT NOT NULL,
    topic TEXT NOT NULL,
    consumer_group TEXT NOT NULL DEFAULT '$Default',
    conn_string_enc TEXT NOT NULL DEFAULT '',
    sasl_mechanism TEXT NOT NULL DEFAULT 'plain',
    sasl_user TEXT NOT NULL DEFAULT '',
    use_tls BOOLEAN NOT NULL DEFAULT TRUE,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    status TEXT NOT NULL DEFAULT 'unknown',
    status_detail TEXT NOT NULL DEFAULT '',
    last_test_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS kinesis_integrations (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    region TEXT NOT NULL,
    stream TEXT NOT NULL,
    access_key_enc TEXT NOT NULL DEFAULT '',
    secret_key_enc TEXT NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    status TEXT NOT NULL DEFAULT 'unknown',
    status_detail TEXT NOT NULL DEFAULT '',
    last_test_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON eventhub_integrations, kinesis_integrations TO qubesight_app;
    END IF;
END $$;
