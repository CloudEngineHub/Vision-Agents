-- +goose Up
SET LOCAL lock_timeout = '5s';

-- llm_data_policy is what every language model that works for the agent has to do with what it is
-- sent, such as {"allow_training": false, "retention": "none"}. NULL asks nothing. hipaa keeps
-- the whole agent with vendors under a business associate agreement.
ALTER TABLE agent_configs
    ADD COLUMN IF NOT EXISTS llm_data_policy JSONB,
    ADD COLUMN IF NOT EXISTS hipaa BOOLEAN NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE agent_configs
    DROP COLUMN IF EXISTS hipaa,
    DROP COLUMN IF EXISTS llm_data_policy;
