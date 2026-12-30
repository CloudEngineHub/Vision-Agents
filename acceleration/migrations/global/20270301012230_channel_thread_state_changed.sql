-- +goose Up
SET LOCAL lock_timeout = '5s';

-- state_changed_at is when, in Chat, the freeze, unfreeze or delete last recorded on the thread
-- channel happened, so a retry of an older one that arrives later changes nothing; deleted says
-- Chat deleted the channel, which no unfreeze reopens.
ALTER TABLE channel_threads ADD COLUMN IF NOT EXISTS state_changed_at timestamptz;
ALTER TABLE channel_threads ADD COLUMN IF NOT EXISTS deleted boolean NOT NULL DEFAULT false;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE channel_threads DROP COLUMN IF EXISTS deleted;
ALTER TABLE channel_threads DROP COLUMN IF EXISTS state_changed_at;
