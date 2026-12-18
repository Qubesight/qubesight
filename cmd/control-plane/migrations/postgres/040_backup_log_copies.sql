-- QubeSight (040): encrypted copies of activity logs while the backup location is SFTP. If the locked store is on, every finalised (sealed) daily file,
-- if off, the full day extracted from ClickHouse, is encrypted with the key of the backup passphrase and written to the SFTP server. The copies are kept for the cold store lock
-- period (cold_years). When the backup location changes (dest) everything is copied again to the new location.

CREATE TABLE IF NOT EXISTS backup_log_copies (
    dest TEXT NOT NULL,                        -- backup location (sftp://user@server:port/path)
    day CHAR(8) NOT NULL,                      -- event day (UTC, YYYYMMDD)
    part TEXT NOT NULL,                        -- cold-<batch>: the locked store's daily file | ch-<n>: the full day from ClickHouse (the next n replaces the previous one)
    dest_key TEXT NOT NULL,
    rows BIGINT NOT NULL,
    bytes BIGINT NOT NULL,
    sha256 VARCHAR(64) NOT NULL,               -- digest of the encrypted file
    key_id VARCHAR(16) NOT NULL,
    copied_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    retain_until TIMESTAMPTZ NOT NULL,
    superseded_at TIMESTAMPTZ,                 -- a newer full copy of the same day was written
    deleted_at TIMESTAMPTZ,                    -- deleted from the backup location (expired or replaced by a newer one)
    PRIMARY KEY (dest, day, part)
);
CREATE INDEX IF NOT EXISTS idx_backup_log_copies_live ON backup_log_copies (dest, day) WHERE deleted_at IS NULL;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON backup_log_copies TO qubesight_app;
    END IF;
END $$;
