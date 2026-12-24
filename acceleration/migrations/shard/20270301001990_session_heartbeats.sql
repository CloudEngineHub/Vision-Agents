-- +goose Up
SET LOCAL lock_timeout = '5s';

-- When the router running a session last said it still runs it, every few minutes. A stop on a
-- row that says it runs while no router claims it in the directory ends the row only once this
-- is old, so a router that lost its claim for a moment (a Redis failover, a stall) keeps its
-- session. Apart from agent_sessions, whose every update is shipped to the index and recorded
-- for a data move. Pruned once old: nothing reads a beat older than an hour. No index on held_at:
-- the table holds the running sessions and an hour of ended ones, which a prune scans, and a beat
-- that changes no indexed column is updated in place (HOT).
CREATE TABLE IF NOT EXISTS session_heartbeats (
    customer_id text NOT NULL,
    session_id text NOT NULL,
    held_at timestamptz NOT NULL,
    PRIMARY KEY (customer_id, session_id)
);

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP TABLE IF EXISTS session_heartbeats;
