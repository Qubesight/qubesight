-- 2.0.141: "already stored" marks of the ingest worker (nothing is stored twice across a rebalance, a patch or a worker restart).
--
-- The worker stores a batch in ClickHouse and only then acknowledges it to Kafka. When the acknowledgement is lost (the consumer group rebalanced while a batch was
-- in flight, the worker was stopped between the two, the coordinator was unreachable) the next reader of the partition starts from the last ACKNOWLEDGED offset and
-- stores the same messages a second time. Before the Kafka acknowledgement the worker now records here the highest offset it has stored per (cluster, topic, partition);
-- a worker that is handed messages at or below this mark does not store them again, it only acknowledges them. Both workers of a cluster read and write this table
-- under a per-partition advisory lock, so two owners of one partition are serialised.
--
-- A mark costs at most a duplicate, never a row: a message is skipped only if the cluster id read at flush time matches, its offset is <= stored_to AND its Kafka
-- message time is <= stored_ts (a message of a re-created log is newer than everything the old log handled).
-- cluster_id: the Kafka cluster's own id. A topic that is re-created (the Redpanda replacement of 2.0.141 builds new brokers with empty data directories and
-- offsets start again at 0) lives in a cluster with ANOTHER id, so a mark of the old log does not match a message of the new one.
-- stored_to: the highest offset of this partition that is durably stored (or quarantined). One row per partition and cluster; a row stays after Kafka has acknowledged
-- past it (the other worker may still hold unwritten messages below it); the worker removes the rows of other clusters a week after their last write.
-- Additive and idempotent (safe on a live HA cluster); the old version does not know the table and ignores it (no DROP is needed for rollback).

CREATE TABLE IF NOT EXISTS ingest_offset_marks (
    cluster_id  TEXT        NOT NULL,
    topic       TEXT        NOT NULL,
    part        INTEGER     NOT NULL,
    stored_to   BIGINT      NOT NULL,
    stored_ts   BIGINT      NOT NULL DEFAULT 0,   -- the highest Kafka message time (epoch ms) among the handled messages; 0 = unknown, never skips
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (cluster_id, topic, part)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON ingest_offset_marks TO qubesight_app;
    END IF;
END $$;
