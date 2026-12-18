-- 2.0.139: the "table is complete" proof of an archive day. If the rows of an archive day are present exactly in the ClickHouse table (global_db_activity_logs), a report reads that day
-- from the table, not from the Parquet files (the table has a primary index and stored flags; reading files is very slow). The proof is the equality of the day's recorded archive digest
-- (cold_days.digest: the hash of all columns, excluding received_at) with the table's FINAL digest and the hash of (log_id, sql_timestamp, received_at).
-- So that the proof does not go stale, the fingerprint of the table's day partitions (part names + row total + last modification) is stored; it is recomputed at query time,
-- and if different the day is read from the archive. The record is per node (shared "replicated" on a replicated table). Additive and idempotent; the old version does not recognise the table
-- (while there is no record the behaviour is the same as today, no DROP is needed for rollback).

CREATE TABLE IF NOT EXISTS cold_day_table_proof (
    day          TEXT        NOT NULL,              -- YYYYMMDD (cold_days.day, UTC)
    node         TEXT        NOT NULL,              -- the ClickHouse node ('replicated' on a replicated table)
    signature    TEXT        NOT NULL,              -- archive identity (cold_days: batch, data_key, digest)
    proof_ver    TEXT        NOT NULL,              -- version of the proof definition
    tbl_fp       TEXT        NOT NULL,              -- fingerprint of the table's day partitions (at proof time)
    proven       BOOLEAN     NOT NULL,              -- the table carries the same row set as the archive
    reason       TEXT        NOT NULL DEFAULT '',   -- the reason if it could not be proven
    table_rows   BIGINT      NOT NULL DEFAULT 0,    -- the table's daily FINAL row count
    arch_r       TEXT        NOT NULL DEFAULT '',   -- digest of the archive files' (log_id, sql_timestamp, received_at): count:total:xor
    verified_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (day, node)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON cold_day_table_proof TO qubesight_app;
    END IF;
END $$;
