-- +goose Up
SET LOCAL lock_timeout = '5s';

-- person_salt makes the Stream user a thread's person writes as a new one after Chat deleted or
-- deactivated the old one, which Chat refuses to write again: '' is the user as before.
ALTER TABLE channel_threads ADD COLUMN IF NOT EXISTS person_salt text NOT NULL DEFAULT '';

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE channel_threads DROP COLUMN IF EXISTS person_salt;
