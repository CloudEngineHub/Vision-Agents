-- +goose Up
SET LOCAL lock_timeout = '5s';

-- A conversation reopened on another router keeps the memory it is kept under, so it opens
-- again. NULL is none, including for rows saved before this column.
ALTER TABLE agent_sessions ADD COLUMN IF NOT EXISTS memory_scope jsonb;

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE agent_sessions DROP COLUMN IF EXISTS memory_scope;
