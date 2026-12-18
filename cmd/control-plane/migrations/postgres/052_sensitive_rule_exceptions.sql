-- 2.0.81: editing of sensitive data rules and false alarm exceptions.
-- - The content of a built-in rule (word/prefix list, value list, pattern, name hints, weight, thresholds) can be changed by the administrator:
-- the content is kept in the built-in row in this table and overridden = TRUE; "revert to default" deletes the content (the code definition applies).
-- - False alarm: when a finding is marked as a false alarm an exception is added to the rule (this rule is not applied on this column/table). Active scan and
-- discovery from logs do not write findings that match this exception; existing ones are deleted immediately. '*' matches everything.
ALTER TABLE sensitivity_rules ADD COLUMN IF NOT EXISTS overridden BOOLEAN NOT NULL DEFAULT FALSE;

CREATE TABLE IF NOT EXISTS sensitivity_rule_exceptions (
    id BIGSERIAL PRIMARY KEY,
    rule_id VARCHAR(64) NOT NULL,
    source VARCHAR(8) NOT NULL DEFAULT '*',        -- scan | log | *
    db_name VARCHAR(255) NOT NULL DEFAULT '*',
    object VARCHAR(255) NOT NULL DEFAULT '*',      -- schema.table (scan) or the object name in the log
    column_name VARCHAR(255) NOT NULL DEFAULT '*',
    reason TEXT NOT NULL DEFAULT '',
    matched VARCHAR(64) NOT NULL DEFAULT '',       -- evidence of the marked finding (the matched word or the masked shape)
    created_by VARCHAR(255) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (rule_id, source, db_name, object, column_name)
);
CREATE INDEX IF NOT EXISTS idx_sensitivity_rule_exceptions_rule ON sensitivity_rule_exceptions (rule_id);
