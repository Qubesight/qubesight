-- QubeSight (050): threat signal feedback (false positive).
-- When an analyst marks a signal as a "false positive" the same signal (the same type, rule, user/application and SQL pattern; or, if "for
-- everyone" was chosen, the same pattern regardless of user) is no longer counted or listed. The pattern digest (template_hash) is a UInt64 in ClickHouse,
-- kept as decimal text. entity_kind/entity empty: for everyone.
-- It only adds (expand-only): the old version does not read this table.
CREATE TABLE IF NOT EXISTS threat_signal_feedback (
    id            BIGSERIAL PRIMARY KEY,
    kind          TEXT NOT NULL CHECK (kind IN ('new_template', 'rule')),
    rule_id       TEXT NOT NULL DEFAULT '',
    entity_kind   TEXT NOT NULL DEFAULT '' CHECK (entity_kind IN ('', 'user', 'program')),
    entity        TEXT NOT NULL DEFAULT '',
    template_hash TEXT NOT NULL CHECK (template_hash ~ '^[0-9]{1,20}$'),
    template      TEXT NOT NULL DEFAULT '',
    note          TEXT NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_by    TEXT NOT NULL DEFAULT '',
    UNIQUE (kind, rule_id, entity_kind, entity, template_hash)
);
