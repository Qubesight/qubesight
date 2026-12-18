-- Scan for MongoDB instances with authentication off (authorisation not enabled): connects without user/password.
-- It applies only when explicitly chosen (no_auth) and only to a MongoDB target; it turns off when a credential is entered.
ALTER TABLE scan_targets ADD COLUMN IF NOT EXISTS no_auth BOOLEAN NOT NULL DEFAULT false;
