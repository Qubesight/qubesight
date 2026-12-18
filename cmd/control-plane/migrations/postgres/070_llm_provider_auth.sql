-- QubeSight (070): scope and identity details on large model providers (2.0.94 lab finding 12).
-- options: non-secret details - Anthropic workspace_id; OpenAI organization / project; Azure azure_auth (key | entra |
--            managed_identity), tenant_id, client_id, authority_host.
-- headers_enc: additional HTTP headers (a JSON object), encrypted; their values never come back from the API (only their names).
-- client_secret_enc: the client secret of the Azure Entra ID service principal, encrypted.
ALTER TABLE llm_providers ADD COLUMN IF NOT EXISTS options JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE llm_providers ADD COLUMN IF NOT EXISTS headers_enc TEXT NOT NULL DEFAULT '';
ALTER TABLE llm_providers ADD COLUMN IF NOT EXISTS client_secret_enc TEXT NOT NULL DEFAULT '';
