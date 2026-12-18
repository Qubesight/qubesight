-- 2.0.100: members marked as false positives in a sensitive data group. The member leaves the group and is not added back at the dynamic rule's next sync
-- (SyncGroups); it is listed under the "False positive" filter and can be reverted (when reverted, if it matches the rule it returns to the group at the next
-- sync). If the group is deleted its records are also deleted.
CREATE TABLE IF NOT EXISTS qs_group_exclusions (
    group_id BIGINT NOT NULL REFERENCES qubesight_groups(group_id) ON DELETE CASCADE,
    db_name VARCHAR(255) NOT NULL DEFAULT '',
    obj VARCHAR(255) NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    prev_source TEXT NOT NULL DEFAULT '',          -- catalog | manual (the source of membership at the moment it was marked)
    level TEXT NOT NULL DEFAULT '',
    labels JSONB NOT NULL DEFAULT '[]'::jsonb,
    regulations JSONB NOT NULL DEFAULT '[]'::jsonb,
    excluded_by TEXT NOT NULL DEFAULT '',
    excluded_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (group_id, db_name, obj)
);
