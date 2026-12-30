-- +goose Up
SET LOCAL lock_timeout = '5s';

-- lease_until is set on the event a drain is sending, until when no other drain of its channel
-- sends. A drain holds no transaction or connection while it calls Meta, so the lease, not a
-- lock, keeps a channel's sends one at a time. It ends when the send does, or at this time when
-- the router died in the middle.
ALTER TABLE chat_bridge_outbox ADD COLUMN IF NOT EXISTS lease_until timestamptz;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE chat_bridge_outbox DROP COLUMN IF EXISTS lease_until;
