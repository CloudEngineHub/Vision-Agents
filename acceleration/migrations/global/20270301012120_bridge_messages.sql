-- +goose Up
SET LOCAL lock_timeout = '5s';

-- bridge_messages maps each WhatsApp message the router sent for a staff message in Chat (its
-- wamid) to that Chat message, so a quoted reply or a reaction names the WhatsApp message and
-- Meta's status webhooks find the Chat message. One Chat message can map to several wamids.
-- The status columns are written from Meta's status webhooks.
CREATE TABLE IF NOT EXISTS bridge_messages (
    wamid text PRIMARY KEY,
    customer_id text NOT NULL,
    stream_app_pk bigint,
    chat_message_id text NOT NULL,
    phone_number_id text NOT NULL,
    recipient text NOT NULL,
    status text,
    status_at timestamptz,
    error_code integer,
    error_title text,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS bridge_messages_chat_message ON bridge_messages (customer_id, chat_message_id);
CREATE INDEX IF NOT EXISTS bridge_messages_created ON bridge_messages (created_at);
-- A status's check for a later message to the same person from the same number that already has
-- it (store.BridgeMessages.Overtaken).
CREATE INDEX IF NOT EXISTS bridge_messages_recipient ON bridge_messages (customer_id, phone_number_id, recipient, created_at);

-- closed_at is when Chat froze or deleted the thread channel: the bridge sends nothing for it
-- until Chat unfreezes it. bridge_sent_at is when, in Chat, the newest staff message the bridge
-- sent was written, so a send of an older one is counted as out of order.
ALTER TABLE channel_threads ADD COLUMN IF NOT EXISTS closed_at timestamptz;
ALTER TABLE channel_threads ADD COLUMN IF NOT EXISTS bridge_sent_at timestamptz;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE channel_threads DROP COLUMN IF EXISTS bridge_sent_at;
ALTER TABLE channel_threads DROP COLUMN IF EXISTS closed_at;
DROP TABLE IF EXISTS bridge_messages;
