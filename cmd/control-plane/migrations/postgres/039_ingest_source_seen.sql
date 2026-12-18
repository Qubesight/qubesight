-- QubeSight (039): daily counters of the source addresses that send events to the log ingest endpoints (Vector syslog TCP, SNMP trap UDP).
-- The "addresses that sent in the last 30 days" suggestions and the "dropped sources" view on the source IP allow list screen (system_settings 'ingest_source_allowlist')
-- are read from this table. The worker collects at short intervals; rows older than 40 days are deleted.

CREATE TABLE IF NOT EXISTS ingest_source_seen (
    transport VARCHAR(16) NOT NULL,          -- syslog | snmp
    source_ip VARCHAR(64) NOT NULL,          -- the sender's address ("*" = memory limit exceeded, bulk count)
    day DATE NOT NULL,                       -- UTC day
    accepted BIGINT NOT NULL DEFAULT 0,
    rejected BIGINT NOT NULL DEFAULT 0,      -- events/packets dropped because they were not in the allow list
    first_seen TIMESTAMPTZ NOT NULL,
    last_seen TIMESTAMPTZ NOT NULL,
    last_rejected_at TIMESTAMPTZ,
    node VARCHAR(128) NOT NULL DEFAULT '',   -- last writing worker (for information)
    PRIMARY KEY (transport, source_ip, day)
);

CREATE INDEX IF NOT EXISTS idx_ingest_source_seen_day ON ingest_source_seen (day);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON ingest_source_seen TO qubesight_app;
    END IF;
END $$;
