-- QubeSight (062): hourly counter of events NOT WRITTEN in the pipeline (the "not recorded" counts on the Pipeline -> Flow screen).
-- kind = builtin (built-in ingest rule) | policy (an IGNORE rule of the ingest policy) | raw (raw text ignore rule, matched in Vector)
-- rule = rule id / "<policy> #<order> <description>" / the name of the system policy
-- Workers (every node in a cluster) add their pending counters every 30 s (ON CONFLICT ... n = n + EXCLUDED.n); the worker deletes rows older than 35 days.
CREATE TABLE IF NOT EXISTS pipeline_drop_counts (
    bucket TIMESTAMPTZ NOT NULL,
    kind TEXT NOT NULL,
    rule TEXT NOT NULL,
    n BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (bucket, kind, rule)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON pipeline_drop_counts TO qubesight_app;
    END IF;
END $$;
