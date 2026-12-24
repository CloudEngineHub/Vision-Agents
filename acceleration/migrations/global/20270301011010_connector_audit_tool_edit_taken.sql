-- +goose Up
SET LOCAL lock_timeout = '5s';

-- A validate that takes a tool edit records it as a tool_edit_taken row. The CHECK keeps every
-- action it allowed, so every stored row still meets it. NOT VALID skips a scan of the table.
ALTER TABLE connector_audit DROP CONSTRAINT IF EXISTS connector_audit_action_check;
ALTER TABLE connector_audit ADD CONSTRAINT connector_audit_action_check CHECK (action IN
    ('grant_created', 'grant_refreshed', 'grant_revoked', 'proxy_call', 'token_export', 'tool_reapproved',
     'tool_edit_taken')) NOT VALID;

-- +goose Down
SET LOCAL lock_timeout = '5s';

-- NOT VALID keeps the tool_edit_taken rows already stored, so a rollback deletes no audit row.
ALTER TABLE connector_audit DROP CONSTRAINT IF EXISTS connector_audit_action_check;
ALTER TABLE connector_audit ADD CONSTRAINT connector_audit_action_check CHECK (action IN
    ('grant_created', 'grant_refreshed', 'grant_revoked', 'proxy_call', 'token_export', 'tool_reapproved')) NOT VALID;
