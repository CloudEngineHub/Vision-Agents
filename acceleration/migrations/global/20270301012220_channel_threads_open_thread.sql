-- +goose NO TRANSACTION
-- +goose Up

-- An external thread links to one open thread channel at a time: a thread channel Chat froze or
-- deleted (closed_at set) lets go of it, so the person's next message opens a new channel. The
-- closed rows stay, keyed as before, for erasure and notices that look a thread up by its key.
-- channel_threads_thread stays for now, since a router of the release before upserts with
-- ON CONFLICT on the thread's columns and no predicate, which only a full unique index answers.
-- A later migration drops it once no such router runs.
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS channel_threads_open_thread
    ON channel_threads (customer_id, connector_id, provider_unit_id, thread_key) WHERE closed_at IS NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS channel_threads_open_thread;
