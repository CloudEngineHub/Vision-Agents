-- +goose Up
SET LOCAL lock_timeout = '5s';

-- A record with an events id has its own events URL, so two such records may name the same provider app.
-- Rows written before this migration keep no events id and stay unique by their provider app id.
ALTER TABLE connector_oauth_clients ADD COLUMN IF NOT EXISTS events_id text;
CREATE UNIQUE INDEX IF NOT EXISTS connector_oauth_clients_events_id ON connector_oauth_clients (events_id) WHERE events_id IS NOT NULL;

-- The index keeps its name, since a router of the release before maps a unique violation by that name.
DROP INDEX IF EXISTS connector_oauth_clients_provider_app;
CREATE UNIQUE INDEX connector_oauth_clients_provider_app ON connector_oauth_clients (connector_id, provider_app_id)
    WHERE provider_app_id <> '' AND events_id IS NULL;

-- Some providers give the signing secret only after the events URL is set, so a record may hold only the provider app id.
ALTER TABLE connector_oauth_clients DROP CONSTRAINT IF EXISTS connector_oauth_clients_client_or_signing_secret;
ALTER TABLE connector_oauth_clients ADD CONSTRAINT connector_oauth_clients_client_or_signing_secret
    CHECK (client_id <> '' OR signing_secret_sealed <> '\x'::bytea OR provider_app_id <> '');

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE connector_oauth_clients DROP CONSTRAINT IF EXISTS connector_oauth_clients_client_or_signing_secret;
ALTER TABLE connector_oauth_clients ADD CONSTRAINT connector_oauth_clients_client_or_signing_secret
    CHECK (client_id <> '' OR signing_secret_sealed <> '\x'::bytea);

DROP INDEX IF EXISTS connector_oauth_clients_provider_app;
CREATE UNIQUE INDEX connector_oauth_clients_provider_app ON connector_oauth_clients (connector_id, provider_app_id)
    WHERE provider_app_id <> '';

DROP INDEX IF EXISTS connector_oauth_clients_events_id;
ALTER TABLE connector_oauth_clients DROP COLUMN IF EXISTS events_id;
