-- +goose Up
SET LOCAL lock_timeout = '5s';

-- The id of the number's routing rule once that rule reads its trunk's call id header. A rule
-- with another id, such as one an older router made, still reads X-Stream-Call-Id and is
-- updated at the next line of the group.
ALTER TABLE phone_numbers ADD COLUMN IF NOT EXISTS hidden_route_id text;

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE phone_numbers DROP COLUMN IF EXISTS hidden_route_id;
