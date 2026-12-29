-- +goose NO TRANSACTION
-- +goose Up

-- Per-customer conversation retention sweep indexes, built without stopping writes; a build
-- that fails is built again in Go (store.usageIndexes).
CREATE INDEX CONCURRENTLY IF NOT EXISTS agent_sessions_retention_idx
    ON agent_sessions (customer_id, GREATEST(created_at, updated_at, last_response_at));
CREATE INDEX CONCURRENTLY IF NOT EXISTS conversation_documents_retention_idx
    ON conversation_documents (customer_id, created_at);
CREATE INDEX CONCURRENTLY IF NOT EXISTS calls_retention_idx
    ON calls (customer_id, GREATEST(started_at, ended_at));
CREATE INDEX CONCURRENTLY IF NOT EXISTS call_bridges_retention_idx
    ON call_bridges (customer_id, GREATEST(created_at, expires_at));
CREATE INDEX CONCURRENTLY IF NOT EXISTS call_legs_retention_idx
    ON call_legs (customer_id, GREATEST(dialed_at, placed_at, started_at, ended_at, decided_at, outcome_ended_at));
CREATE INDEX CONCURRENTLY IF NOT EXISTS recordings_retention_idx
    ON recordings (customer_id, GREATEST(created_at, updated_at, completed_at));

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS recordings_retention_idx;
DROP INDEX CONCURRENTLY IF EXISTS call_legs_retention_idx;
DROP INDEX CONCURRENTLY IF EXISTS call_bridges_retention_idx;
DROP INDEX CONCURRENTLY IF EXISTS calls_retention_idx;
DROP INDEX CONCURRENTLY IF EXISTS conversation_documents_retention_idx;
DROP INDEX CONCURRENTLY IF EXISTS agent_sessions_retention_idx;
