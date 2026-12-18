-- QubeSight cluster (041, Enterprise: ha_cluster): previous cluster jobs per node. job kept only the last job: a job that was interrupted or failed
-- (e.g. the downgrade job of an automatic update) became invisible when the next job started. When a new job starts the previous job is moved here (newest
-- first, at most 20; an interrupted job as "interrupted"). It only adds (expand-only).
ALTER TABLE cluster_nodes ADD COLUMN IF NOT EXISTS job_history JSONB NOT NULL DEFAULT '[]'::jsonb;
