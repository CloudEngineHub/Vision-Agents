-- +goose NO TRANSACTION
-- +goose Up

-- Global conversation retention sweep indexes, built without stopping writes; a build that
-- fails is built again in Go (store.usageIndexes).
CREATE INDEX CONCURRENTLY IF NOT EXISTS episodes_retention_idx
    ON episodes (customer_id, GREATEST(created_at, started_at, ended_at, last_message_at))
    WHERE status <> 'in_progress';
CREATE INDEX CONCURRENTLY IF NOT EXISTS channel_threads_retention_idx
    ON channel_threads (customer_id, GREATEST(created_at, last_inbound_at));
CREATE INDEX CONCURRENTLY IF NOT EXISTS channel_thread_messages_created_idx
    ON channel_thread_messages (created_at);
CREATE INDEX CONCURRENTLY IF NOT EXISTS channel_turns_lease_idx
    ON channel_turns (lease_until);
CREATE INDEX CONCURRENTLY IF NOT EXISTS scheduled_tasks_channel_thread_idx
    ON scheduled_tasks (customer_id, channel_thread)
    WHERE channel_thread <> '' AND state IN ('active', 'paused');

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS scheduled_tasks_channel_thread_idx;
DROP INDEX CONCURRENTLY IF EXISTS channel_turns_lease_idx;
DROP INDEX CONCURRENTLY IF EXISTS channel_thread_messages_created_idx;
DROP INDEX CONCURRENTLY IF EXISTS channel_threads_retention_idx;
DROP INDEX CONCURRENTLY IF EXISTS episodes_retention_idx;
