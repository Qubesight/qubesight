ALTER TABLE scheduled_jobs
    ADD COLUMN recurrence TEXT NOT NULL DEFAULT 'daily'
        CHECK (recurrence IN ('daily', 'weekly', 'monthly')),
    ADD COLUMN local_minute SMALLINT NOT NULL DEFAULT 0
        CHECK (local_minute BETWEEN 0 AND 59),
    ADD COLUMN weekdays SMALLINT[] NOT NULL DEFAULT ARRAY[1,2,3,4,5,6,7]::SMALLINT[],
    ADD COLUMN month_day SMALLINT NOT NULL DEFAULT 1
        CHECK (month_day BETWEEN 0 AND 31);

-- The old hour-only schedule remains daily at HH:00 after this migration.
-- month_day=0 means the last day of each month.
