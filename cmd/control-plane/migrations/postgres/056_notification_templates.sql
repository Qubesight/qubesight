-- QubeSight (056): notification templates (Settings -> Notifications -> Notification templates). The subject of the alert e-mail, the HTML and plain text
-- body and the MSG part of the outgoing syslog message can be customised with a Go template; an empty text means the built-in format. It only adds
-- (expand-only): the old version does not read these columns and sends with the built-in format.
ALTER TABLE notification_settings
    ADD COLUMN IF NOT EXISTS tpl_mail_subject TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS tpl_mail_html    TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS tpl_mail_text    TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS tpl_syslog       TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS tpl_syslog_no_sd BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS tpl_updated_at   TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS tpl_updated_by   TEXT NOT NULL DEFAULT '';
