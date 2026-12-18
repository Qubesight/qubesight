-- QubeSight (038): "Reviewed" mark for intervention events in the locked store. A marked event raises no alarm and is not counted; the record is not deleted
-- (who reviewed it, when and with which note is kept, and is also written to the audit trail).

ALTER TABLE cold_store_events
    ADD COLUMN IF NOT EXISTS acknowledged_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS acknowledged_by TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS ack_note TEXT NOT NULL DEFAULT '';
