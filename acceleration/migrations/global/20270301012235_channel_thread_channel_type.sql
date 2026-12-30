-- +goose Up
SET LOCAL lock_timeout = '5s';

-- channel_type is the Stream Chat channel type of the thread channel. A router before this
-- release made every thread channel, WhatsApp's too, of the agent type, so a row from before, or
-- one such a router links while the release rolls out, is agent; this release writes bridge for a
-- new WhatsApp thread. An agent channel stays the thread's channel until it closes.
ALTER TABLE channel_threads ADD COLUMN IF NOT EXISTS channel_type text NOT NULL DEFAULT 'agent';

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE channel_threads DROP COLUMN IF EXISTS channel_type;
