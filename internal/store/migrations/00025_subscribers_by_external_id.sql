-- +goose NO TRANSACTION
-- +goose Up

-- The dashboard pages subscribers by external id and searches them by prefix. In the
-- "C" collation a prefix is one index range, so a search reads only matching rows
-- whatever the database's collation. Built concurrently so subscriber writes continue;
-- an interrupted build's invalid index is dropped first.
DROP INDEX CONCURRENTLY IF EXISTS subscribers_external_c;
CREATE INDEX CONCURRENTLY IF NOT EXISTS subscribers_external_c ON subscribers (env_id, (external_id COLLATE "C"));

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS subscribers_external_c;
