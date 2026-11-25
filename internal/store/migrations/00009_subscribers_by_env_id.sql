-- +goose NO TRANSACTION
-- +goose Up

-- Keyset pagination over one environment's subscribers (the planner). Built
-- concurrently so subscriber writes continue during an upgrade; that cannot run inside
-- a transaction. If it is interrupted, drop the invalid index and migrate again.
CREATE INDEX CONCURRENTLY IF NOT EXISTS subscribers_by_env_id ON subscribers (env_id, id);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS subscribers_by_env_id;
