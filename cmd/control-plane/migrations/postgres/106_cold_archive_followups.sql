-- 2.0.140: duplicate keys in archive days and the "restore missing days from the archive" job.
--
-- cold_day_dups: days in which the same (sql_timestamp, log_id) key occurs more than once in the archive daily files. Locked files are never rewritten;
-- readers (report, count, export, evidence, restore) count the row with the NEWEST received_at once per key (the hot table's ReplacingMergeTree
-- rule). The measurement is bound to the day signature (cold_days: batch, data_key, digest): if the files change the record goes stale and is measured again.
-- cause_ref: evidence of the cause (e.g. the same Guardium archive file processed twice) and cause_at: the earliest moment the duplicate rows were taken.
CREATE TABLE IF NOT EXISTS cold_day_dups (
    day            TEXT        NOT NULL PRIMARY KEY,   -- YYYYMMDD (UTC event day)
    signature      TEXT        NOT NULL,               -- archive identity at the time of measurement
    rows_total     BIGINT      NOT NULL,               -- row count in the archive files (raw)
    rows_distinct  BIGINT      NOT NULL,               -- one row per key
    dup_rows       BIGINT      NOT NULL,               -- rows_total - rows_distinct
    same_content   BIGINT      NOT NULL DEFAULT 0,     -- of the duplicates, those whose content is exactly the same (the same row written twice)
    versions       BIGINT      NOT NULL DEFAULT 0,     -- versions with different content (the newest wins)
    first_received TIMESTAMPTZ,                        -- the oldest received_at of the duplicate rows
    last_received  TIMESTAMPTZ,                        -- the newest received_at of the duplicate rows
    cause          TEXT        NOT NULL DEFAULT '',
    cause_en       TEXT        NOT NULL DEFAULT '',
    measured_ms    INTEGER     NOT NULL DEFAULT 0,     -- duration of the measurement
    measured_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- cold_restore_jobs: "load missing days from the archive into hot" jobs. Persistent: if the process restarts the job continues where it left off (a loaded day is skipped).
CREATE TABLE IF NOT EXISTS cold_restore_jobs (
    id             BIGSERIAL   PRIMARY KEY,
    state          TEXT        NOT NULL DEFAULT 'running',   -- running | done | failed | cancelled
    days           JSONB       NOT NULL DEFAULT '[]',        -- [{day, rows_expected, rows_loaded, state, error}]
    started_by     TEXT        NOT NULL DEFAULT '',
    started_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    heartbeat_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at    TIMESTAMPTZ,
    cancel_requested BOOLEAN   NOT NULL DEFAULT FALSE,
    est_bytes      BIGINT      NOT NULL DEFAULT 0,
    disk_before    DOUBLE PRECISION NOT NULL DEFAULT 0,      -- disk usage in the preview (%)
    disk_after     DOUBLE PRECISION NOT NULL DEFAULT 0,      -- estimated usage in the preview (%)
    rows_loaded    BIGINT      NOT NULL DEFAULT 0,
    error          TEXT        NOT NULL DEFAULT '',
    error_en       TEXT        NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_cold_restore_jobs_state ON cold_restore_jobs (state, started_at DESC);

-- witness_disk_daily: daily sample of the witness node's disk usage (the witness has no worker, host_metrics is not written): the leader measures over SSH every 5 minutes, the last value per day is kept;
-- the disk forecast (how many days it lasts) is computed from these samples.
CREATE TABLE IF NOT EXISTS witness_disk_daily (
    node        TEXT        NOT NULL,
    day         DATE        NOT NULL,
    first_used  BIGINT      NOT NULL,   -- bytes used at the day's first measurement
    last_used   BIGINT      NOT NULL,   -- the day's last measurement
    total_bytes BIGINT      NOT NULL,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (node, day)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON cold_day_dups, cold_restore_jobs, witness_disk_daily TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE cold_restore_jobs_id_seq TO qubesight_app;
    END IF;
END $$;
