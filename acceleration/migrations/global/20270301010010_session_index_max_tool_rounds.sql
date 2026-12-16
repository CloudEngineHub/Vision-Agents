-- +goose Up
SET LOCAL lock_timeout = '5s';

-- Session lists read the same model from the shared index and from each shard.
ALTER TABLE session_index ADD COLUMN IF NOT EXISTS max_tool_rounds bigint;

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE session_index DROP COLUMN IF EXISTS max_tool_rounds;
