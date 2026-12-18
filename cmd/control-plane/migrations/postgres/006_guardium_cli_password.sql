-- Keep the encrypted bootstrap CLI password in the metadata source of truth.
-- The engine-config action can still accept an action-only password when this
-- column is empty; that request value is never stored.
ALTER TABLE guardium_cm_settings
    ADD COLUMN IF NOT EXISTS cli_password_enc TEXT NOT NULL DEFAULT '';
