-- QubeSight cold tier (090): the LOCKED QUARANTINE of the "seal without these rows" decision (third independent review F1/F3/F4). It only adds; 089 is not rewritten.
--
-- The decision no longer DELETES rows: the rows decided on are first written in the locked store to a separate object (late-exceptions/v1/<id>/rows.parquet + manifest.json; OUTSIDE the daily files and blocks,
-- never mixed into the archive record); the decision counts as valid only when the record AND the quarantine object are locked (state = 'sealed'). Verification counts exactly these (log_id, received_at, content)
-- triples as "known, excluded"; the hot month is dropped only if every row is in the archive or in the sealed quarantine.
-- state: legacy (089's decision without quarantine: INVALID, a new decision is needed) | pending (decided, quarantine not yet locked: INVALID) | sealed | refused (the set changed before sealing).
DROP INDEX IF EXISTS uq_cold_late_exceptions_day_digest;
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS scope TEXT NOT NULL DEFAULT 'day';                   -- day | block
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS block_start TIMESTAMPTZ;                              -- scope = block: start of the original block
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT '';                        -- scope = block: blk | fin
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS scope_key TEXT NOT NULL DEFAULT '';
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS state TEXT NOT NULL DEFAULT 'legacy';
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS days TEXT[] NOT NULL DEFAULT '{}';                    -- event days of the rows in quarantine
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS recv_min TIMESTAMPTZ;                                 -- received_at range of the rows in quarantine
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS recv_max TIMESTAMPTZ;
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS files JSONB NOT NULL DEFAULT '[]';                    -- [{key, rows}]: karantina nesneleri
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS manifest_key TEXT NOT NULL DEFAULT '';
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS sealed_at TIMESTAMPTZ;                                -- the record and quarantine were locked
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS superseded_at TIMESTAMPTZ;                            -- the rows were later taken into the archive: the decision no longer says "not in the archive"
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS superseded_note TEXT NOT NULL DEFAULT '';
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS tried_at TIMESTAMPTZ;
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS last_error TEXT NOT NULL DEFAULT '';
ALTER TABLE cold_late_exceptions ADD COLUMN IF NOT EXISTS last_error_en TEXT NOT NULL DEFAULT '';
-- A second pending decision cannot be opened for the same scope; a second (pending or sealed) decision cannot be opened for the same set.
CREATE UNIQUE INDEX IF NOT EXISTS uq_cold_late_exceptions_pending ON cold_late_exceptions (scope_key) WHERE state = 'pending' AND scope_key <> '';
CREATE UNIQUE INDEX IF NOT EXISTS uq_cold_late_exceptions_scope_digest ON cold_late_exceptions (scope_key, digest) WHERE state IN ('pending', 'sealed') AND scope_key <> '';
CREATE INDEX IF NOT EXISTS idx_cold_late_exceptions_state ON cold_late_exceptions (state);

-- Version gate (rolling upgrade): the schema does not want a binary older than this version to run the cold tier round (system_settings 'cold_tier_gate' is kept separately; see coldtier_gate.go).
