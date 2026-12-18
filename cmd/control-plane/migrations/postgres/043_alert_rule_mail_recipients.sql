-- QubeSight (043): e-mail recipients of an alert rule. When the rule fires (and when the alert resolves) mail goes to these addresses with the SMTP server in Settings -> General -> Outgoing Alert
-- E-mail; delivery is done from the notification queue (notification_outbox) with retry and dead letter.
-- It only adds (expand-only): the old version does not read these columns, an empty list is the old behaviour.
ALTER TABLE alert_rules ADD COLUMN IF NOT EXISTS mail_recipients JSONB NOT NULL DEFAULT '[]'::jsonb;

-- Recipients specific to the queue row: if empty the channel's own recipients are used; if filled (rule recipients) it is sent only to these addresses.
ALTER TABLE notification_outbox ADD COLUMN IF NOT EXISTS recipients JSONB NOT NULL DEFAULT '[]'::jsonb;

-- The in-house CA (PEM) that signs the outgoing mail server's certificate. If empty the system trust store is used.
ALTER TABLE smtp_settings ADD COLUMN IF NOT EXISTS mail_ca_pem TEXT NOT NULL DEFAULT '';
