-- QubeSight (044): pinned host keys of Guardium SSH connections (SEC-02 #8). The Guardium CLI (Central Manager and collectors,
-- port 22) and the archive server (ssh/sftp) of restore environments no longer send a password without verifying the host key: for every endpoint
-- (purpose + host:port) the SHA256 fingerprint of the approved key is kept here. The record is written with administrator confirmation (connection test, integration
-- setup, applying the SNMP setting to the device) or, when there is no record, at the first connection of the background job (with an audit record).
-- It only adds (expand-only): the old version does not read this table.
CREATE TABLE IF NOT EXISTS guardium_ssh_host_keys (
    purpose TEXT NOT NULL,                       -- guardium_cli | guardium_archive
    address TEXT NOT NULL,                       -- host:port (host in lower case)
    fingerprint TEXT NOT NULL,                   -- "SHA256:..."
    key_type TEXT NOT NULL DEFAULT '',           -- ssh-ed25519, ecdsa-sha2-nistp256, ssh-rsa …
    pin_source TEXT NOT NULL DEFAULT '',         -- confirmed: the administrator approved | first_use: first connection of the background job
    pinned_by TEXT NOT NULL DEFAULT '',
    pinned_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (purpose, address)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON guardium_ssh_host_keys TO qubesight_app;
    END IF;
END $$;
