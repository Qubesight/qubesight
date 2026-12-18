-- QubeSight cluster (026, Enterprise: ha_cluster): the servers registered by the "Add cluster node" wizard.
--
-- The password is never stored: the server is connected to once with the password and the product's SSH public key is installed, then it is connected to only with the key.
-- host_key_fp is the SSH host key fingerprint the user approved; every connection accepts only this. The product's SSH identity (private key,
-- encrypted with GUARDIUM_SECRET_KEY) is in the system_settings 'cluster_ssh' record. It only adds (expand-only).
CREATE TABLE IF NOT EXISTS cluster_nodes (
    id BIGSERIAL PRIMARY KEY,
    name VARCHAR(64) NOT NULL UNIQUE,
    address VARCHAR(255) NOT NULL,
    ssh_port INT NOT NULL DEFAULT 22,
    ssh_user VARCHAR(64) NOT NULL,
    host_key_fp VARCHAR(128) NOT NULL,
    role VARCHAR(16) NOT NULL,                       -- full | witness
    status VARCHAR(16) NOT NULL DEFAULT 'enrolled',  -- enrolled | unreachable
    facts JSONB NOT NULL DEFAULT '{}'::jsonb,
    checks JSONB NOT NULL DEFAULT '[]'::jsonb,
    preflight VARCHAR(8) NOT NULL DEFAULT '',        -- pass | warn | fail
    last_error TEXT NOT NULL DEFAULT '',
    created_by VARCHAR(128) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    checked_at TIMESTAMPTZ,
    UNIQUE (address, ssh_port)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON cluster_nodes TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE cluster_nodes_id_seq TO qubesight_app;
    END IF;
END $$;
