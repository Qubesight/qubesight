-- QubeSight Assurance (022): EE-13 hardening (independent review findings). Add/extend only: the previous version works without problems with these changes.

-- A tuple member is at most 5 components x 128 characters + separators (VARCHAR(512) would not suffice): so that a record cannot fail to be added after it has been written to Guardium.
ALTER TABLE guardium_ignore_rules ALTER COLUMN member TYPE TEXT;

-- Last revert attempt (wait for retries).
ALTER TABLE guardium_ignore_rules ADD COLUMN IF NOT EXISTS attempt_at TIMESTAMPTZ;

-- The alert rule that produced the suggestion: the detector closes its own pending suggestions and does not touch the suggestion of another rule.
ALTER TABLE guardium_ignore_proposals ADD COLUMN IF NOT EXISTS detector_rule VARCHAR(64) NOT NULL DEFAULT '';

-- A single "live" entry at a time for a tuple and level: active, being written (applying) or not reverted (revert_failed; it may still be in Guardium).
DROP INDEX IF EXISTS uq_ign_rules_active;
CREATE UNIQUE INDEX IF NOT EXISTS uq_ign_rules_live ON guardium_ignore_rules (tuple_key, mode) WHERE status IN ('active', 'applying', 'revert_failed');
CREATE INDEX IF NOT EXISTS idx_ign_rules_created ON guardium_ignore_rules (created_at);
