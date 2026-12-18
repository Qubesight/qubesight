-- QubeSight (067): large language model providers the assistant can use (Enterprise).
--   kind: openai | anthropic | azure_openai | azure_foundry | gemini | mistral | bedrock | openai_compatible | ollama
-- Secret values (API key or AWS secret key; AWS session token) are stored encrypted in secret_enc / session_token_enc
-- (secrets.Encrypt) and never come back from the API.
-- active: the provider the assistant uses (at most one row). If there is none or it does not respond, the local model (Gemma) is used.
-- mask_literals: when event data goes to the model the values (literals) in SQL are masked; on by default.
CREATE TABLE IF NOT EXISTS llm_providers (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL,
    base_url TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    api_version TEXT NOT NULL DEFAULT '',
    region TEXT NOT NULL DEFAULT '',
    access_key_id TEXT NOT NULL DEFAULT '',
    secret_enc TEXT NOT NULL DEFAULT '',
    session_token_enc TEXT NOT NULL DEFAULT '',
    ca_pem TEXT NOT NULL DEFAULT '',
    mask_literals BOOLEAN NOT NULL DEFAULT TRUE,
    timeout_seconds INTEGER NOT NULL DEFAULT 30,
    active BOOLEAN NOT NULL DEFAULT FALSE,
    last_test_at TIMESTAMPTZ,
    last_test_ok BOOLEAN,
    last_test_ms INTEGER,
    last_test_error TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    updated_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS llm_providers_one_active ON llm_providers (active) WHERE active;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON llm_providers TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE llm_providers_id_seq TO qubesight_app;
    END IF;
END $$;
