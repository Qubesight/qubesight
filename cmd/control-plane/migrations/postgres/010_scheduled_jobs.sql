-- One durable schedule row per task. Future scheduled reports and scans use
-- the same table with their own job_type and task_key.
CREATE TABLE IF NOT EXISTS scheduled_jobs (
    task_key TEXT PRIMARY KEY,
    job_type TEXT NOT NULL,
    target_id TEXT NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    local_hour SMALLINT NOT NULL CHECK (local_hour BETWEEN 0 AND 23),
    time_zone TEXT NOT NULL DEFAULT 'Europe/Istanbul',
    last_checked_date DATE,
    last_dispatched_at TIMESTAMPTZ,
    last_status TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (job_type, target_id)
);
CREATE INDEX IF NOT EXISTS scheduled_jobs_due_idx
    ON scheduled_jobs (job_type, enabled, local_hour, last_checked_date);
