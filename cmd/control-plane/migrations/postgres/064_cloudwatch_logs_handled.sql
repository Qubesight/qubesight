-- QubeSight (064): events in the overlap window of the CloudWatch Logs direct read that were PROCESSED but not written to the event table (server rows that
-- are not recorded, those dropped by an ingest rule, those that fell into the Unrecognised logs queue). When the reader restarts or the lease is handed over the
-- last 5 minutes are read again; written events are recognised by the log_id in ClickHouse, these by this table: the counter is not incremented twice, a row
-- deleted from the queue does not come back. Key = first 16 bytes of SHA-256(log stream \0 eventId); deleted when the event time (ms) falls below the overlap.
-- It only adds.

CREATE TABLE IF NOT EXISTS cloudwatch_logs_handled (
    integration_id TEXT NOT NULL,
    log_group TEXT NOT NULL,
    event_key BYTEA NOT NULL,
    event_ts_ms BIGINT NOT NULL,
    PRIMARY KEY (integration_id, log_group, event_key)
);

CREATE INDEX IF NOT EXISTS cloudwatch_logs_handled_ts_idx ON cloudwatch_logs_handled (integration_id, log_group, event_ts_ms);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON cloudwatch_logs_handled TO qubesight_app;
    END IF;
END $$;
