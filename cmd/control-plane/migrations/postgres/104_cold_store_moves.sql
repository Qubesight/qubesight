-- 2.0.140: moving the archive (a physical copy to the witness node, a verified copy to the company's S3). Append-only (expand-only): the old version does not touch these tables.
-- cold_store_moves: a single job state machine (every step can be re-entered; on restart it continues from the step it was at).
CREATE TABLE IF NOT EXISTS cold_store_moves (
    id             BIGSERIAL PRIMARY KEY,
    target         TEXT        NOT NULL,                 -- witness | s3
    state          TEXT        NOT NULL DEFAULT 'planned', -- planned | running | ready | window | switched | verifying | kept | retired | rolled_back | failed
    step           TEXT        NOT NULL DEFAULT '',      -- the step in progress / last completed
    steps          JSONB       NOT NULL DEFAULT '[]'::jsonb, -- [{key,state,detail,started_at,ended_at}]
    params         JSONB       NOT NULL DEFAULT '{}'::jsonb, -- non-secret inputs (witness name, directory, target bucket ...)
    secrets_enc    TEXT        NOT NULL DEFAULT '',      -- encrypted secret inputs (the target S3 key)
    plan           JSONB       NOT NULL DEFAULT '{}'::jsonb,
    progress       JSONB       NOT NULL DEFAULT '{}'::jsonb, -- byte/file/object counters, speed, estimated finish
    source_cfg     JSONB       NOT NULL DEFAULT '{}'::jsonb, -- the cold_tier setting before the move (for rollback; the secret key encrypted)
    auto_cutover   BOOLEAN     NOT NULL DEFAULT FALSE,
    started_by     TEXT        NOT NULL DEFAULT '',
    started_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    cutover_at     TIMESTAMPTZ,
    switched_at    TIMESTAMPTZ,
    verified_at    TIMESTAMPTZ,
    keep_until     TIMESTAMPTZ,                          -- eski depo bu tarihe kadar durur
    retired_at     TIMESTAMPTZ,
    retired_by     TEXT        NOT NULL DEFAULT '',
    rolled_back_at TIMESTAMPTZ,
    rolled_back_by TEXT        NOT NULL DEFAULT '',
    error          TEXT        NOT NULL DEFAULT '',
    error_en       TEXT        NOT NULL DEFAULT '',
    lease_owner    TEXT        NOT NULL DEFAULT '',
    lease_until    TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_cold_store_moves_active ON cold_store_moves ((1)) WHERE state IN ('running', 'ready', 'window', 'switched', 'verifying', 'failed');
CREATE INDEX IF NOT EXISTS idx_cold_store_moves_started ON cold_store_moves (started_at DESC);

-- Per-object record for the move to the company's S3 (continues from where it left off on restart).
CREATE TABLE IF NOT EXISTS cold_store_move_items (
    move_id       BIGINT      NOT NULL,
    key           TEXT        NOT NULL,
    src_version   TEXT        NOT NULL DEFAULT '',
    kind          TEXT        NOT NULL,                  -- daily | daily_manifest | block | block_manifest | late_record | quarantine | quarantine_manifest | backup | other
    size          BIGINT      NOT NULL DEFAULT 0,
    sha256        TEXT        NOT NULL DEFAULT '',       -- content digest of the source version (computed while reading)
    retain_until  TIMESTAMPTZ,
    lock_mode     TEXT        NOT NULL DEFAULT '',
    legal_hold    BOOLEAN     NOT NULL DEFAULT FALSE,
    dst_version   TEXT        NOT NULL DEFAULT '',
    state         TEXT        NOT NULL DEFAULT 'pending', -- pending | copied | verified | locked | error
    error         TEXT        NOT NULL DEFAULT '',
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (move_id, key, src_version)
);
CREATE INDEX IF NOT EXISTS idx_cold_store_move_items_state ON cold_store_move_items (move_id, state);

-- Large intermediate data of the move job (source inventory: gzip JSON). In a separate table so as not to bloat row reads.
CREATE TABLE IF NOT EXISTS cold_store_move_blobs (
    move_id    BIGINT      NOT NULL,
    name       TEXT        NOT NULL,
    data       BYTEA       NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (move_id, name)
);

-- Version id history: every record re-pinned during a move (old id -> new id, digest equal). APPEND-ONLY so that the evidence chain can be explained.
CREATE TABLE IF NOT EXISTS cold_store_pin_history (
    id          BIGSERIAL PRIMARY KEY,
    move_id     BIGINT      NOT NULL,
    moved_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    moved_by    TEXT        NOT NULL DEFAULT '',
    source      TEXT        NOT NULL,                    -- cold_days.data | cold_days.manifest | cold_late_exceptions.file | cold_late_exceptions.manifest | backup_aux_copies
    ref         TEXT        NOT NULL DEFAULT '',         -- day/batch or quarantine number
    key         TEXT        NOT NULL,
    old_version TEXT        NOT NULL DEFAULT '',
    new_version TEXT        NOT NULL DEFAULT '',
    digest      TEXT        NOT NULL DEFAULT '',
    note        TEXT        NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_cold_store_pin_history_move ON cold_store_pin_history (move_id);
CREATE INDEX IF NOT EXISTS idx_cold_store_pin_history_key ON cold_store_pin_history (key);
DROP TRIGGER IF EXISTS trg_cold_store_pin_history_no_update_delete ON cold_store_pin_history;
CREATE TRIGGER trg_cold_store_pin_history_no_update_delete BEFORE UPDATE OR DELETE ON cold_store_pin_history FOR EACH ROW EXECUTE FUNCTION qs_append_only();

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON cold_store_moves, cold_store_move_items, cold_store_move_blobs TO qubesight_app;
        GRANT SELECT, INSERT ON cold_store_pin_history TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE cold_store_moves_id_seq, cold_store_pin_history_id_seq TO qubesight_app;
    END IF;
END $$;
