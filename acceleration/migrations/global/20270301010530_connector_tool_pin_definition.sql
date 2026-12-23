-- +goose Up
SET LOCAL lock_timeout = '5s';

-- A validate shows what changed in a paused tool, so a pin keeps the definition it was pinned at.
ALTER TABLE connector_tool_pins ADD COLUMN IF NOT EXISTS definition jsonb;

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE connector_tool_pins DROP COLUMN IF EXISTS definition;
