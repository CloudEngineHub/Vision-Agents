-- +goose Up
SET LOCAL lock_timeout = '5s';

-- The scopes an app asks its users for at one connector, when it asks for fewer than the
-- connector's manifest lists. No row means the full list.
CREATE TABLE IF NOT EXISTS connector_scope_subsets (
    customer_id text NOT NULL,
    connector_id text NOT NULL,
    scopes jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT connector_scope_subsets_pkey PRIMARY KEY (customer_id, connector_id),
    CONSTRAINT connector_scope_subsets_scopes_check CHECK (CASE WHEN jsonb_typeof(scopes) = 'array' THEN jsonb_array_length(scopes) > 0 ELSE false END)
);

-- +goose Down
DROP TABLE IF EXISTS connector_scope_subsets;
