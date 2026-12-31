-- +goose Up
SET LOCAL lock_timeout = '5s';

-- Private per-account vendor cost schedules, intentionally separate from customer sell
-- price_list_entries so changing vendor contract rates never regenerates customer prices.
CREATE TABLE IF NOT EXISTS provider_cost_card_entries (
    id           BIGSERIAL PRIMARY KEY,
    cost_card    TEXT NOT NULL,
    change       TEXT NOT NULL,
    modality     TEXT NOT NULL,
    provider     TEXT NOT NULL,
    model        TEXT NOT NULL,
    region       TEXT NOT NULL,
    attributes   JSONB,
    rates        JSONB,
    tiers        JSONB,
    withdrawn    BOOLEAN NOT NULL DEFAULT false,
    effective_at TIMESTAMPTZ NOT NULL DEFAULT current_timestamp,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT current_timestamp
);

CREATE INDEX IF NOT EXISTS provider_cost_card_entries_lookup_idx
    ON provider_cost_card_entries (cost_card, modality, provider, model, region, effective_at DESC, id DESC);

-- +goose Down
DROP INDEX IF EXISTS provider_cost_card_entries_lookup_idx;
DROP TABLE IF EXISTS provider_cost_card_entries;
