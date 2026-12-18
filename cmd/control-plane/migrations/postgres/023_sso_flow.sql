-- QubeSight Identity (023): temporary state of the SSO (OIDC authorization code + PKCE) sign-in flow (EE-14).
--
-- It only adds (expand-only): the previous version does not know this table and works without problems with the new schema.
-- The state and the browser binding cookie are NEVER stored in plain text; only their SHA-256 digests are kept. Records are single-use and short-lived (10 min);
-- every new flow cleans up the expired ones. The table is in the database so that, while the control-plane runs in several copies (old/new copy during a patch), the return can land on another
-- copy.
CREATE TABLE IF NOT EXISTS auth_sso_flows (
    id           VARCHAR(40)  PRIMARY KEY,
    state_hash   CHAR(64)     NOT NULL UNIQUE,
    binding_hash CHAR(64)     NOT NULL,
    nonce        VARCHAR(128) NOT NULL,
    verifier     VARCHAR(128) NOT NULL,
    return_to    VARCHAR(512) NOT NULL DEFAULT '/',
    mode         VARCHAR(8)   NOT NULL DEFAULT 'login',   -- login | probe (administrator test sign-in: does not open a session, shows the result)
    created_by   VARCHAR(128) NOT NULL DEFAULT '',        -- probe: the administrator who started it
    created_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    expires_at   TIMESTAMPTZ  NOT NULL,
    consumed_at  TIMESTAMPTZ,
    result       JSONB,                                   -- probe result (contains no token)
    client_ip    VARCHAR(64)  NOT NULL DEFAULT ''         -- client key (IPv4 or IPv6 /64): for the per-client pending flow limit
);
CREATE INDEX IF NOT EXISTS idx_auth_sso_flows_expires ON auth_sso_flows (expires_at);
CREATE INDEX IF NOT EXISTS idx_auth_sso_flows_client ON auth_sso_flows (client_ip, created_at);
