-- 2.0.139: report alert conditions (docs/REPORT_BASED_ALERTS.md). A numeric column threshold (value_above / value_below), the percentage change
-- relative to the previous run (change_pct) and per-group alerts. The whole condition lives in condition_spec as JSON; the condition/threshold columns keep carrying the type and row threshold for
-- compatibility with old code. All additive and idempotent (safe on a live HA cluster).

ALTER TABLE report_alerts ADD COLUMN IF NOT EXISTS condition_spec JSONB NOT NULL DEFAULT '{}'::jsonb;  -- reportalert.Condition (empty = condition/threshold)
ALTER TABLE report_alerts ADD COLUMN IF NOT EXISTS firing_groups JSONB NOT NULL DEFAULT '[]'::jsonb;   -- fingerprints of the groups that meet the condition in a per-group alert
ALTER TABLE report_alerts ADD COLUMN IF NOT EXISTS last_value DOUBLE PRECISION;                       -- numeric result of the last evaluation (total or change %)

ALTER TABLE report_alert_runs ADD COLUMN IF NOT EXISTS value DOUBLE PRECISION;                        -- numeric column total or percentage change
ALTER TABLE report_alert_runs ADD COLUMN IF NOT EXISTS groups_met INTEGER NOT NULL DEFAULT 0;         -- number of groups that meet the condition (per-group alert)
ALTER TABLE report_alert_runs ADD COLUMN IF NOT EXISTS note VARCHAR(32) NOT NULL DEFAULT '';          -- no_baseline | groups_capped | partial
