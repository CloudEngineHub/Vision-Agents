-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE session_index ADD COLUMN IF NOT EXISTS ephemeral BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE session_index DROP COLUMN IF EXISTS ephemeral;
