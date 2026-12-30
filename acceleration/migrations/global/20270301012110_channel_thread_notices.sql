-- +goose Up
SET LOCAL lock_timeout = '5s';

-- notices are the states the channel bridge last announced in a thread channel with a system
-- message (window closed, opted out), one bit each; notice_seq counts the announcements, so each
-- one has a message id of its own and a retried post is written once.
ALTER TABLE channel_threads ADD COLUMN IF NOT EXISTS notices smallint NOT NULL DEFAULT 0;
ALTER TABLE channel_threads ADD COLUMN IF NOT EXISTS notice_seq bigint NOT NULL DEFAULT 0;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE channel_threads DROP COLUMN IF EXISTS notice_seq;
ALTER TABLE channel_threads DROP COLUMN IF EXISTS notices;
