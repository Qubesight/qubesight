-- QubeSight cold tier (088): late rows. The locked archive is the audit product's record: it does not silently take in a row that is not in the locked copy.
-- Within a limited lag window (after block transfer, before the day is sealed) automatic completion is done and recorded PERMANENTLY;
-- every difference outside the window (a sealed day, old violations) stays as an open violation until an administrator's explicit approval (cold_late_completions.mode = 'acknowledged').
-- It only adds (the 028/029/030 tables are kept).

-- Heal/comparison error: the round does not stop, the error and attempt time are written to the record (for backoff BEFORE the LIMIT in SQL).
ALTER TABLE cold_blocks ADD COLUMN IF NOT EXISTS heal_tried_at TIMESTAMPTZ;
ALTER TABLE cold_blocks ADD COLUMN IF NOT EXISTS heal_error TEXT NOT NULL DEFAULT '';
ALTER TABLE cold_day_checks ADD COLUMN IF NOT EXISTS heal_tried_at TIMESTAMPTZ;
ALTER TABLE cold_day_checks ADD COLUMN IF NOT EXISTS heal_error TEXT NOT NULL DEFAULT '';
-- The moment the day's verification started (ClickHouse clock, seconds): if the partition's part changed after this (a late row) the verification is stale and blocks dropping from the hot tier.
ALTER TABLE cold_day_checks ADD COLUMN IF NOT EXISTS hot_mod_at TIMESTAMPTZ;
-- The status screen reads the error/wait records: only the filled ones are indexed (cold_blocks can be hundreds of thousands of rows).
CREATE INDEX IF NOT EXISTS idx_cold_blocks_heal_error ON cold_blocks (block_start) WHERE heal_error <> '';
CREATE INDEX IF NOT EXISTS idx_cold_day_checks_heal_error ON cold_day_checks (day) WHERE heal_error <> '';

-- Daily merge series: a large day is split into several daily files (series = the first file of the series, more = a file follows it, late = there is a late row file
-- among the sources). Rebuilding of dashboard summaries is queued only for days with late rows or days sealed before.
ALTER TABLE cold_days ADD COLUMN IF NOT EXISTS series INT NOT NULL DEFAULT 0;
ALTER TABLE cold_days ADD COLUMN IF NOT EXISTS more BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE cold_days ADD COLUMN IF NOT EXISTS late BOOLEAN NOT NULL DEFAULT FALSE;

-- Key separation of the late row file: so that two writers for the same block do not get colliding file names and a half-finished write (file/manifest written, no record)
-- is written with a new key on the next attempt and the old one marked "abandoned" (its manifest is invalidated with an empty record).
CREATE TABLE IF NOT EXISTS cold_late_slots (
    base_start TIMESTAMPTZ NOT NULL,          -- start of the original block
    late_kind VARCHAR(8) NOT NULL,            -- late | latef
    off_ms INT NOT NULL,                      -- block_start of the late row file = base_start + off_ms milliseconds
    reserved_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    reserved_by VARCHAR(64) NOT NULL DEFAULT '',
    state VARCHAR(12) NOT NULL DEFAULT 'writing', -- writing | committed | abandoned
    PRIMARY KEY (base_start, late_kind, off_ms)
);

-- Administrator approval: "complete the archive with these N rows". The request is permanent (who, when, how many rows, which block/day); the background round does the work.
CREATE TABLE IF NOT EXISTS cold_late_acks (
    id BIGSERIAL PRIMARY KEY,
    scope VARCHAR(8) NOT NULL,                  -- block | day
    block_start TIMESTAMPTZ,                    -- start of the original block (scope = block)
    kind VARCHAR(8) NOT NULL DEFAULT 'blk',     -- blk | fin (scope = block)
    day CHAR(8) NOT NULL DEFAULT '',            -- event day (scope = day)
    expected_rows BIGINT NOT NULL,              -- row count shown in the approval dialog
    requested_by VARCHAR(128) NOT NULL,
    requested_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    note TEXT NOT NULL DEFAULT '',
    status VARCHAR(12) NOT NULL DEFAULT 'requested', -- requested | running | done | failed
    rows BIGINT NOT NULL DEFAULT 0,             -- rows actually locked
    finished_at TIMESTAMPTZ,
    error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_cold_late_acks_status ON cold_late_acks (status, requested_at);

-- Permanent record: "N late rows were locked at time T by X" (one record per late row file, written in the same transaction as the file).
-- mode: auto (inside the window, system) | acknowledged (administrator approval; ack_id) | earlier_build (a build before 2.0.138 had already locked them).
CREATE TABLE IF NOT EXISTS cold_late_completions (
    id BIGSERIAL PRIMARY KEY,
    block_start TIMESTAMPTZ NOT NULL,           -- start of the original block
    kind VARCHAR(8) NOT NULL DEFAULT 'blk',     -- blk | fin (the original block type)
    days TEXT[] NOT NULL DEFAULT '{}',          -- event days of the locked rows (YYYYMMDD)
    mode VARCHAR(16) NOT NULL,
    ack_id BIGINT,
    rows BIGINT NOT NULL DEFAULT 0,
    locked_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    locked_by VARCHAR(128) NOT NULL DEFAULT '', -- system | administrator user name | earlier build
    late_blocks JSONB NOT NULL DEFAULT '[]'::jsonb, -- [{block_start, kind, rows}] the late row files created
    note TEXT NOT NULL DEFAULT '',
    object_key TEXT NOT NULL DEFAULT '',        -- the permanent record object in the locked store (if empty not yet written; the round writes it)
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_cold_late_completions_days ON cold_late_completions USING GIN (days);
CREATE INDEX IF NOT EXISTS idx_cold_late_completions_block ON cold_late_completions (block_start, kind);

-- Late rows that a build before 2.0.138 had already locked (lab: day 2026-09-07, the 14:00 block): derived from the existing late/latef records, no new
-- locking or locked-object change is made. This migration runs at a time when the new code has written no late rows: every existing late file is from an old build.
WITH lb AS (
    SELECT date_bin('10 minutes', block_start, TIMESTAMPTZ '2000-01-01 00:00:00+00') AS base, kind, block_start, rows, exported_at, days
    FROM cold_blocks WHERE kind IN ('late', 'latef') AND rows > 0
)
INSERT INTO cold_late_completions (block_start, kind, days, mode, rows, locked_at, locked_by, late_blocks, note)
SELECT base, CASE WHEN kind = 'latef' THEN 'fin' ELSE 'blk' END,
       (SELECT coalesce(array_agg(DISTINCT d ORDER BY d), '{}') FROM lb l2, unnest(l2.days) d WHERE l2.base = lb.base AND l2.kind = lb.kind),
       'earlier_build', sum(rows), min(exported_at), 'earlier build',
       jsonb_agg(jsonb_build_object('block_start', block_start, 'kind', kind, 'rows', rows) ORDER BY block_start),
       'late rows locked automatically by an earlier build before the lateness window existed'
FROM lb
WHERE NOT EXISTS (SELECT 1 FROM cold_late_completions WHERE mode = 'earlier_build')
GROUP BY base, kind;

-- The number range of existing late row files counts as reserved.
INSERT INTO cold_late_slots (base_start, late_kind, off_ms, state, reserved_by)
SELECT date_bin('10 minutes', block_start, TIMESTAMPTZ '2000-01-01 00:00:00+00'), kind,
       round(extract(epoch FROM (block_start - date_bin('10 minutes', block_start, TIMESTAMPTZ '2000-01-01 00:00:00+00'))) * 1000)::int, 'committed', 'earlier build'
FROM cold_blocks WHERE kind IN ('late', 'latef')
ON CONFLICT DO NOTHING;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qubesight_app') THEN
        GRANT SELECT, INSERT, UPDATE ON cold_late_slots, cold_late_acks, cold_late_completions TO qubesight_app;
        GRANT USAGE, SELECT ON SEQUENCE cold_late_acks_id_seq, cold_late_completions_id_seq TO qubesight_app;
    END IF;
END $$;
