-- QubeSight (035): the parameter values (and column order) the user saved in Guardium reports are moved to PostgreSQL.
-- On existing installations the records in ClickHouse are transferred once at control-plane start. It only adds.

CREATE TABLE IF NOT EXISTS guardium_report_saved_params (
    report_name TEXT NOT NULL,
    param_key TEXT NOT NULL,
    param_value TEXT NOT NULL DEFAULT '%',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (report_name, param_key)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON guardium_report_saved_params TO qubesight_app;
    END IF;
END $$;
