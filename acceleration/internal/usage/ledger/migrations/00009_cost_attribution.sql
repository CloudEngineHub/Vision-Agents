-- +goose Up
SET LOCAL lock_timeout = '5s';

-- Expand-only internal provider binding and cost-card attribution columns on usage_events.
-- Optional with empty defaults so older producers and readers remain compatible.
ALTER TABLE usage_events
    ADD COLUMN IF NOT EXISTS binding_id          TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS binding_revision    TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS processor           TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS invoice_account_ref TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS cost_card           TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS cost_version        TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS cost_region         TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS operation           TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS logical_work_id     TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS attempt_id          TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE usage_events
    DROP COLUMN IF EXISTS attempt_id,
    DROP COLUMN IF EXISTS logical_work_id,
    DROP COLUMN IF EXISTS operation,
    DROP COLUMN IF EXISTS cost_region,
    DROP COLUMN IF EXISTS cost_version,
    DROP COLUMN IF EXISTS cost_card,
    DROP COLUMN IF EXISTS invoice_account_ref,
    DROP COLUMN IF EXISTS processor,
    DROP COLUMN IF EXISTS binding_revision,
    DROP COLUMN IF EXISTS binding_id;
