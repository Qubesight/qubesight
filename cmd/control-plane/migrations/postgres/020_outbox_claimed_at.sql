-- Notification queue: records the moment at which we put a record into the "sending" state.
-- It prevents another instance (e.g. the new version started during a blue/green update) from taking a record being sent by a running instance for crashed and
-- putting it back in the queue. It only adds: the previous version does not use this column and works without problems with the new schema.
ALTER TABLE notification_outbox ADD COLUMN IF NOT EXISTS claimed_at TIMESTAMPTZ;
