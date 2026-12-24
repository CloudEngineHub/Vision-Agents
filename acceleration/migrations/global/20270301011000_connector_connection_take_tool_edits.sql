-- +goose Up
SET LOCAL lock_timeout = '5s';

-- An app that trusts its custom MCP server can let a validate take the server's tool edits
-- without an approval. A constant default makes this a metadata-only change.
ALTER TABLE connector_connections ADD COLUMN IF NOT EXISTS take_tool_edits boolean NOT NULL DEFAULT false;

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE connector_connections DROP COLUMN IF EXISTS take_tool_edits;
