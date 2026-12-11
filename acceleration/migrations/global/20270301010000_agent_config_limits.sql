-- +goose Up
SET LOCAL lock_timeout = '5s';

-- limits bounds how many concurrent sessions an agent config may run and how long a voice
-- session may last. NULL means the router's defaults (100 concurrent, 30m duration); 0 in
-- either field means unlimited.
ALTER TABLE agent_configs ADD COLUMN IF NOT EXISTS limits jsonb;

-- +goose Down
ALTER TABLE agent_configs DROP COLUMN IF EXISTS limits;
