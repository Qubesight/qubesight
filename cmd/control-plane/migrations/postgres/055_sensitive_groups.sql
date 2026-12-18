-- Sensitive data groups (Assurance Center -> Groups). The existing group catalogue (qubesight_groups, Guardium compatible) is extended:
-- kind=dynamic groups compute their membership themselves from the sensitive data catalogue by rule (label, regulation, level, name pattern) after every
-- reclassification; static groups are managed by hand. Object members (database + object) are kept in qs_group_objects
-- (Guardium-style single members stay in qubesight_group_members). Every membership change is written to qs_group_history (audit trail).
ALTER TABLE qubesight_groups ADD COLUMN IF NOT EXISTS group_key TEXT;
ALTER TABLE qubesight_groups ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'static';
ALTER TABLE qubesight_groups ADD COLUMN IF NOT EXISTS category TEXT NOT NULL DEFAULT 'general';
ALTER TABLE qubesight_groups ADD COLUMN IF NOT EXISTS rule JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE qubesight_groups ADD COLUMN IF NOT EXISTS builtin BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE qubesight_groups ADD COLUMN IF NOT EXISTS name_en TEXT NOT NULL DEFAULT '';
ALTER TABLE qubesight_groups ADD COLUMN IF NOT EXISTS notes TEXT NOT NULL DEFAULT '';
ALTER TABLE qubesight_groups ADD COLUMN IF NOT EXISTS created_by TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS qubesight_groups_key_uidx ON qubesight_groups (group_key) WHERE group_key IS NOT NULL;
CREATE INDEX IF NOT EXISTS qubesight_groups_category_idx ON qubesight_groups (category);

CREATE TABLE IF NOT EXISTS qs_group_objects (
    group_id BIGINT NOT NULL REFERENCES qubesight_groups(group_id) ON DELETE CASCADE,
    db_name VARCHAR(255) NOT NULL DEFAULT '',
    obj VARCHAR(255) NOT NULL,
    source TEXT NOT NULL DEFAULT 'manual',          -- catalog (dinamik kural) | manual (elle)
    level TEXT NOT NULL DEFAULT '',
    labels JSONB NOT NULL DEFAULT '[]'::jsonb,
    regulations JSONB NOT NULL DEFAULT '[]'::jsonb,
    added_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    added_by TEXT NOT NULL DEFAULT '',
    is_new BOOLEAN NOT NULL DEFAULT true,           -- not reviewed yet (the alert still processes immediately)
    reviewed_by TEXT NOT NULL DEFAULT '',
    reviewed_at TIMESTAMPTZ,
    PRIMARY KEY (group_id, db_name, obj)
);
CREATE INDEX IF NOT EXISTS qs_group_objects_obj_idx ON qs_group_objects (db_name, obj);
CREATE INDEX IF NOT EXISTS qs_group_objects_new_idx ON qs_group_objects (group_id) WHERE is_new;

CREATE TABLE IF NOT EXISTS qs_group_history (
    id BIGSERIAL PRIMARY KEY,
    group_id BIGINT NOT NULL,
    group_name TEXT NOT NULL DEFAULT '',
    action TEXT NOT NULL,                           -- added | removed | reviewed | created | updated | deleted
    db_name VARCHAR(255) NOT NULL DEFAULT '',
    obj VARCHAR(255) NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT '',
    actor TEXT NOT NULL DEFAULT '',
    details JSONB NOT NULL DEFAULT '{}'::jsonb,
    at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS qs_group_history_group_idx ON qs_group_history (group_id, at DESC);
CREATE INDEX IF NOT EXISTS qs_group_history_at_idx ON qs_group_history (at DESC);
