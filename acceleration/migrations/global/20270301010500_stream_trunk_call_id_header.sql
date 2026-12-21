-- +goose Up
SET LOCAL lock_timeout = '5s';

-- The SIP header the rules of a shared line read the call id from. Empty means X-Stream-Call-Id,
-- which any sender can set.
ALTER TABLE stream_trunks ADD COLUMN IF NOT EXISTS call_id_header text NOT NULL DEFAULT '';

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE stream_trunks DROP COLUMN IF EXISTS call_id_header;
