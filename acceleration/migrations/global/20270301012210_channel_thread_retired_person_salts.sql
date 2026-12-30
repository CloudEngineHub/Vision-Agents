-- +goose Up
SET LOCAL lock_timeout = '5s';

-- retired_person_salts are the person_salt values a thread moved away from, '' (the first user)
-- included, so Chat erasing a user the thread's person no longer writes as still finds the thread.
ALTER TABLE channel_threads ADD COLUMN IF NOT EXISTS retired_person_salts text[] NOT NULL DEFAULT '{}';

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE channel_threads DROP COLUMN IF EXISTS retired_person_salts;
