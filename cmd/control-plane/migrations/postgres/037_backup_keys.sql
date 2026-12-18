-- QubeSight (037): backup encryption keys derived from the backup passphrase. The key itself is encrypted with the server key (so that scheduled backups
-- are taken without asking for a passphrase); the salt and parameters (descriptor) are not secret and are also written to every backup destination. When the passphrase changes the old record is
-- retired (retired_at) but not deleted: old backups can still be opened on this server. There is a single active key at a time.

CREATE TABLE IF NOT EXISTS backup_keys (
    key_id TEXT PRIMARY KEY,
    descriptor JSONB NOT NULL,
    key_enc TEXT NOT NULL,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    retired_at TIMESTAMPTZ
);

CREATE UNIQUE INDEX IF NOT EXISTS backup_keys_one_active ON backup_keys ((TRUE)) WHERE retired_at IS NULL;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON backup_keys TO qubesight_app;
    END IF;
END $$;
