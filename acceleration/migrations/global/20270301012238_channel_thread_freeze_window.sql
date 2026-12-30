-- +goose Up
SET LOCAL lock_timeout = '5s';

-- Each column is IF NOT EXISTS: earlier versions of this branch added some of them, and a database that
-- ran one of those keeps what it added.
-- frozen_at and unfrozen_at are the latest freeze of the channel and the unfreeze after it, kept
-- once it is open again, so an event Chat wrote while it was frozen is ignored however late it
-- arrives.
ALTER TABLE channel_threads ADD COLUMN IF NOT EXISTS frozen_at timestamptz;
ALTER TABLE channel_threads ADD COLUMN IF NOT EXISTS unfrozen_at timestamptz;
-- prior_unfrozen_at is the unfreeze before unfrozen_at when unfrozen_at's freeze has not arrived:
-- that freeze came after it, so a late freeze at or before it starts no window.
ALTER TABLE channel_threads ADD COLUMN IF NOT EXISTS prior_unfrozen_at timestamptz;
-- last_frozen_at is the latest freeze recorded, in Chat's time: a late unfreeze inside the window
-- starts it again there when that freeze came after the unfreeze.
ALTER TABLE channel_threads ADD COLUMN IF NOT EXISTS last_frozen_at timestamptz;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE channel_threads DROP COLUMN IF EXISTS last_frozen_at;
ALTER TABLE channel_threads DROP COLUMN IF EXISTS prior_unfrozen_at;
ALTER TABLE channel_threads DROP COLUMN IF EXISTS unfrozen_at;
ALTER TABLE channel_threads DROP COLUMN IF EXISTS frozen_at;
