-- QubeSight Metadata Schema — Initial Migration (001)

CREATE TABLE IF NOT EXISTS schema_migrations (
    version INT PRIMARY KEY,
    name VARCHAR(255) NOT NULL,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS metadata_assets (
    id VARCHAR(64) PRIMARY KEY,
    name VARCHAR(255) NOT NULL,
    source_type VARCHAR(64) NOT NULL,
    source_id VARCHAR(128) NOT NULL,
    engine VARCHAR(64) NOT NULL,
    host VARCHAR(255) NOT NULL,
    port INT NOT NULL,
    db_name VARCHAR(255) NOT NULL,
    environment VARCHAR(64) NOT NULL DEFAULT 'production',
    tags JSONB NOT NULL DEFAULT '[]'::jsonb,
    status VARCHAR(64) NOT NULL DEFAULT 'active',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_assets_source ON metadata_assets(source_type, source_id);
CREATE INDEX IF NOT EXISTS idx_assets_engine ON metadata_assets(engine);
CREATE INDEX IF NOT EXISTS idx_assets_status ON metadata_assets(status);

CREATE TABLE IF NOT EXISTS metadata_checkpoints (
    source_id VARCHAR(128) NOT NULL,
    stream_or_topic VARCHAR(255) NOT NULL DEFAULT '',
    partition_or_shard VARCHAR(128) NOT NULL DEFAULT '',
    sequence_number VARCHAR(255) NOT NULL DEFAULT '',
    offset_pos BIGINT NOT NULL DEFAULT 0,
    consumer_id VARCHAR(128) NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (source_id, stream_or_topic, partition_or_shard)
);

CREATE TABLE IF NOT EXISTS metadata_quarantine (
    id VARCHAR(64) PRIMARY KEY,
    source_type VARCHAR(64) NOT NULL,
    source_id VARCHAR(128) NOT NULL,
    raw_payload TEXT NOT NULL,
    raw_hash VARCHAR(64) NOT NULL,
    error_detail TEXT NOT NULL,
    parser_version VARCHAR(32) NOT NULL DEFAULT 'v1.0.0',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_quarantine_source ON metadata_quarantine(source_type, source_id);
CREATE INDEX IF NOT EXISTS idx_quarantine_created ON metadata_quarantine(created_at);
