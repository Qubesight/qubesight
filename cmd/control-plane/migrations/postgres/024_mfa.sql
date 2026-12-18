-- QubeSight Identity (024): built-in two-step verification (MFA: TOTP + recovery codes, EE-15).
--
-- It only adds (expand-only): the previous version does not know these columns/tables and works without problems with the new schema. (If a patch is rolled back the old version does not know MFA,
-- so the second step is NOT asked; docs/MFA.md.) `mfa_enabled` and `mfa_secret_enc` come from 014; here only the missing pieces are added.
--
-- * mfa_enrolled_at : the moment the enrolment was completed; also used as the "enrolment generation" (the same enrolment token cannot be confirmed twice).
-- * mfa_last_step   : the highest accepted TOTP time step. A code of the same or an older step is rejected (replay protection);
-- the update is a single conditional UPDATE, so it is atomic across control-plane copies.
-- * auth_mfa_recovery_codes : ONLY the keyed digest (HMAC-SHA256) of the recovery codes; single-use (used_at).
-- * auth_mfa_challenges     : the temporary record of a sign-in whose password has been verified and that waits for the second step. The token sent to the client is NEVER stored in plain text
-- (only its SHA-256 digest); single-use, 5 min lifetime, with an attempt counter. It lives in the database because the control-plane runs in
-- several copies (old/new copy during a patch) and the second step can land on another copy.
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS mfa_enrolled_at TIMESTAMPTZ;
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS mfa_last_step BIGINT NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS auth_mfa_recovery_codes (
    user_id    VARCHAR(64) NOT NULL REFERENCES auth_users(id) ON DELETE CASCADE,
    code_hash  CHAR(64)    NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    used_at    TIMESTAMPTZ,
    PRIMARY KEY (user_id, code_hash)
);

CREATE TABLE IF NOT EXISTS auth_mfa_challenges (
    id_hash     CHAR(64)     PRIMARY KEY,
    user_id     VARCHAR(64)  NOT NULL REFERENCES auth_users(id) ON DELETE CASCADE,
    auth_method VARCHAR(16)  NOT NULL,                    -- local | ldap (SSO accounts are exempt from MFA)
    groups      JSONB        NOT NULL DEFAULT '[]'::jsonb, -- LDAP groups: the session is opened with these when the second step is done
    must_change BOOLEAN      NOT NULL DEFAULT FALSE,       -- "password must be changed" computed at the password step
    policy_ok   BOOLEAN,                                   -- "password meets the policy" computed at the password step
    client_ip   VARCHAR(64)  NOT NULL DEFAULT '',
    user_agent  VARCHAR(255) NOT NULL DEFAULT '',
    attempts    INT          NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    expires_at  TIMESTAMPTZ  NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_auth_mfa_challenges_expires ON auth_mfa_challenges (expires_at);
CREATE INDEX IF NOT EXISTS idx_auth_mfa_challenges_user ON auth_mfa_challenges (user_id, created_at);
