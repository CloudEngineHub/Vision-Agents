-- +goose Up
SET LOCAL lock_timeout = '5s';

-- moderation sends user messages and final assistant replies through Stream Moderation with
-- force_moderation enabled when true.
ALTER TABLE agent_configs
    ADD COLUMN IF NOT EXISTS moderation BOOLEAN NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE agent_configs
    DROP COLUMN IF EXISTS moderation;
