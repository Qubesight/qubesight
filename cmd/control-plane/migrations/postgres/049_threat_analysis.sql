-- QubeSight (049): Tehdit Analizi.
-- threat_rules: the rule catalogue. Built-in rules are in code; only their on/off state (builtin = TRUE) and the custom rules written by the administrator
-- (builtin = FALSE, an RE2 regular expression applied to the SQL text) are kept here.
-- assistant_settings: the address of the question-answer assistant (local language model); a single row, the default if there is no row (the local "assistant" service).
-- It only adds (expand-only): the old version does not read these tables.
CREATE TABLE IF NOT EXISTS threat_rules (
    id          TEXT PRIMARY KEY,
    builtin     BOOLEAN NOT NULL DEFAULT FALSE,
    name        TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    pattern     TEXT NOT NULL DEFAULT '',
    severity    TEXT NOT NULL DEFAULT 'medium' CHECK (severity IN ('low', 'medium', 'high')),
    enabled     BOOLEAN NOT NULL DEFAULT TRUE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_by  TEXT NOT NULL DEFAULT '',
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_by  TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS assistant_settings (
    id         SMALLINT PRIMARY KEY DEFAULT 0 CHECK (id = 0),
    url        TEXT NOT NULL DEFAULT '',
    api_key    TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_by TEXT NOT NULL DEFAULT ''
);
