-- +goose NO TRANSACTION
-- +goose Up
-- A day's usage and credit of every organization: no other index starts with the time, so
-- that read scanned the whole table.
-- The indexes are built without stopping writes. A build that fails leaves an invalid index
-- and goose runs this migration again, so the run first drops what a failed build left.
DROP INDEX CONCURRENTLY IF EXISTS usage_events_occurred_idx;
CREATE INDEX CONCURRENTLY usage_events_occurred_idx ON usage_events (occurred_at);
DROP INDEX CONCURRENTLY IF EXISTS credit_entries_created_idx;
CREATE INDEX CONCURRENTLY credit_entries_created_idx ON credit_entries (created_at);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS credit_entries_created_idx;
DROP INDEX CONCURRENTLY IF EXISTS usage_events_occurred_idx;
