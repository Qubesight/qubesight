-- QubeSight (036): Central Manager API fields (OAuth client secret, token type, API status, last check) are added to PostgreSQL.
-- All Guardium integration settings are now in guardium_cm_settings; the old copy in ClickHouse is transferred once at start.

ALTER TABLE guardium_cm_settings
    ADD COLUMN IF NOT EXISTS client_secret_enc TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS api_token_type TEXT NOT NULL DEFAULT 'Bearer',
    ADD COLUMN IF NOT EXISTS api_status TEXT NOT NULL DEFAULT 'not_configured',
    ADD COLUMN IF NOT EXISTS api_status_detail TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS last_checked_at TIMESTAMPTZ;
