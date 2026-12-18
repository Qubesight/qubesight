-- 2.0.139: archive day verification record (report pruning). The summary (dash_facts_hourly) keeps the day's event count WITHOUT counting duplicate versions; the archive daily file
-- may also carry ReplacingMergeTree versions that have not merged yet (restore duplication): cold_days.rows > distinct key count. Therefore the equality
-- check counted these days as "unverifiable" and read them in full. The record stores the distinct key count extracted once from the day's archive file(s) by reading only the key and digest size columns,
-- and the information "do all versions of a key have the same digest sizes". If the signature (the batch/data_key/digest dump of the cold_days rows)
-- changes (a re-sealed or changed archive) the record is invalid.
-- Additive and idempotent; the old version does not recognise the table and ignores it (no DROP is needed for rollback). While there is no record the behaviour is the same as today.

CREATE TABLE IF NOT EXISTS cold_day_verification (
    day           TEXT        PRIMARY KEY,           -- YYYYMMDD (cold_days.day)
    signature     TEXT        NOT NULL,              -- archive identity (cold_days: batch, data_key, digest)
    dims_version  TEXT        NOT NULL,              -- version of the size hash definition
    file_rows     BIGINT      NOT NULL,              -- row count in the files (must match cold_days.rows)
    distinct_keys BIGINT      NOT NULL,              -- distinct (sql_timestamp, log_id)
    dims_agree    BOOLEAN     NOT NULL,              -- all versions of every key have the same digest sizes
    verified_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON cold_day_verification TO qubesight_app;
    END IF;
END $$;
