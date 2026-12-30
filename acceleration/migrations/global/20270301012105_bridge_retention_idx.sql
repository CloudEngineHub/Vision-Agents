-- +goose NO TRANSACTION
-- +goose Up

-- The threads with no inbound message for a while, and the deliveries received a while ago,
-- which their prunes delete (store.ChannelThreads.Prune, store.ChannelDeliveries.Prune). Built
-- without stopping writes; a build that fails is built again in Go (store.usageIndexes).
CREATE INDEX CONCURRENTLY IF NOT EXISTS channel_threads_last_inbound_idx
    ON channel_threads (last_inbound_at);
CREATE INDEX CONCURRENTLY IF NOT EXISTS channel_deliveries_received_idx
    ON channel_deliveries (received_at);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS channel_deliveries_received_idx;
DROP INDEX CONCURRENTLY IF EXISTS channel_threads_last_inbound_idx;
