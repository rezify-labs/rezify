-- +goose NO TRANSACTION
-- +goose Up

-- The batch worker's device page (ListActiveDeviceRefsPage) read about one heap page per
-- row in the Phase 1.8 load tests. This index holds every column the page reads, in its
-- order, so the page is an index-only scan with no sort. It replaces
-- devices_by_subscriber, whose (env_id, subscriber_id) prefix it keeps for the other
-- queries. Cost: last_seen_at is in the index, so a re-registration is no longer a HOT
-- update. Built concurrently so device writes continue. An interrupted build leaves an
-- invalid devices_page behind; it is dropped first, so a rerun builds it again instead
-- of skipping it and then dropping the old index with no usable one left.
DROP INDEX CONCURRENTLY IF EXISTS devices_page;
CREATE INDEX CONCURRENTLY IF NOT EXISTS devices_page ON devices (env_id, subscriber_id, id)
    INCLUDE (provider, installation_id, last_seen_at) WHERE active;
DROP INDEX CONCURRENTLY IF EXISTS devices_by_subscriber;

-- +goose Down
CREATE INDEX CONCURRENTLY IF NOT EXISTS devices_by_subscriber ON devices (env_id, subscriber_id) WHERE active;
DROP INDEX CONCURRENTLY IF EXISTS devices_page;
