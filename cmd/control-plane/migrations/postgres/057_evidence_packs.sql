-- QubeSight (057): every Assurance evidence pack that is produced is stored. The verification link at the very top of the document (HTML/PDF) that goes to the auditor
-- (/assurance/evidence/verify/<pack_sha256>) opens this record: the platform recomputes the canonical SHA-256, verifies the Ed25519 signature with the public key
-- in the pack and checks that the key is one of the installation's own audit signing keys (assurance_keys).
-- It only adds (expand-only): the old version does not read this table.
CREATE TABLE IF NOT EXISTS evidence_packs (
    pack_sha256 TEXT PRIMARY KEY,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_by  TEXT NOT NULL DEFAULT '',
    key_id      TEXT NOT NULL DEFAULT '',
    pack        JSONB NOT NULL
);

CREATE INDEX IF NOT EXISTS evidence_packs_created_at_idx ON evidence_packs (created_at DESC);
