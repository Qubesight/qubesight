-- QubeSight (058): the delivery queue (notification_outbox) is filtered and counted by time range (Notifications -> Delivery queue,
-- paged list), and finished rows (sent/dead) that exceed the retention period are also deleted by created_at. The existing idx_outbox_channel
-- (channel_id, created_at) cannot be used without a channel filter; an index on created_at alone is added. It only adds.
CREATE INDEX IF NOT EXISTS idx_outbox_created ON notification_outbox (created_at);
