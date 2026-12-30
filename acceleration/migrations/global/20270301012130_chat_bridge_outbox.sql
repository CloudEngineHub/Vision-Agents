-- +goose Up
SET LOCAL lock_timeout = '5s';

-- chat_bridge_outbox holds each ChatBridge event of a channel Chat delivered, so the worker sends
-- a channel's events in the order Chat wrote them (occurred_at, then arrival) rather than the
-- order their tasks run. An event is ready once its task ran, after the hold that lets an earlier
-- one still in flight from Chat arrive. A done row keeps only its key, for 3 days, so a retried
-- task does not act on its event again.
CREATE TABLE IF NOT EXISTS chat_bridge_outbox (
    key text PRIMARY KEY CHECK (key <> ''),
    channel_id text NOT NULL,
    occurred_at timestamptz NOT NULL,
    seq bigserial NOT NULL,
    stream_app_pk bigint NOT NULL,
    request bytea,
    ready boolean NOT NULL DEFAULT false,
    attempts integer NOT NULL DEFAULT 0,
    received_at timestamptz NOT NULL DEFAULT now(),
    done_at timestamptz
);
CREATE INDEX IF NOT EXISTS chat_bridge_outbox_pending ON chat_bridge_outbox (channel_id, occurred_at, seq) WHERE done_at IS NULL;
CREATE INDEX IF NOT EXISTS chat_bridge_outbox_done ON chat_bridge_outbox (done_at) WHERE done_at IS NOT NULL;

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TABLE IF EXISTS chat_bridge_outbox;
