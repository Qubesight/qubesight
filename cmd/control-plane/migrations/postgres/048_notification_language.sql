-- QubeSight (048): notification language. Alert, test and report delivery e-mails, chat (Slack/Teams), PagerDuty and webhook notifications
-- are written in this language (tr | en). A single-row settings table; Turkish if there is no row. It only adds (expand-only): the old version does not read this
-- table and sends its notifications in Turkish.
CREATE TABLE IF NOT EXISTS notification_settings (
    id         SMALLINT PRIMARY KEY DEFAULT 0 CHECK (id = 0),
    language   TEXT NOT NULL DEFAULT 'tr' CHECK (language IN ('tr', 'en')),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_by TEXT NOT NULL DEFAULT ''
);
