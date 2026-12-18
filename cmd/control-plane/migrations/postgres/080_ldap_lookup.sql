-- 2.0.121: person lookup. The ticket plan looks up accounts that are not in the directory in LDAP itself; the identity order (DB user / OS user) and the customer-specific
-- name normalisation rule are in the ticket settings. The last check state of an LDAP/database-sourced entry is kept in the account directory (if the person left
-- it is marked, not deleted). All idempotent and additive.

ALTER TABLE person_ticket_settings ADD COLUMN IF NOT EXISTS ldap_lookup BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE person_ticket_settings ADD COLUMN IF NOT EXISTS identity_order TEXT NOT NULL DEFAULT 'db_first';   -- db_first | os_first | db_only | os_only
ALTER TABLE person_ticket_settings ADD COLUMN IF NOT EXISTS name_rule TEXT NOT NULL DEFAULT '{}';             -- identnorm.Rule JSON

ALTER TABLE account_directory ADD COLUMN IF NOT EXISTS source_state VARCHAR(24) NOT NULL DEFAULT '';          -- '' | ok | not_found | no_mail | ambiguous | gone
ALTER TABLE account_directory ADD COLUMN IF NOT EXISTS source_checked_at TIMESTAMPTZ;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'account_directory_source_chk') THEN
        ALTER TABLE account_directory DROP CONSTRAINT account_directory_source_chk;
    END IF;
    ALTER TABLE account_directory ADD CONSTRAINT account_directory_source_chk CHECK (source IN ('manual', 'csv', 'ldap', 'db'));
END
$$;
