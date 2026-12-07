-- +goose NO TRANSACTION
-- +goose Up

-- Anonymous devices not seen for 180 days are deleted by maintenance: the public app key
-- alone can add them. The SDKs register again every 30 days (0.1.1), so a device still in
-- use is never that old. The index holds only anonymous rows, oldest first, so the sweep
-- never reads identified devices. Built concurrently so device writes continue; a leftover
-- invalid index from an interrupted build is dropped first.
DROP INDEX CONCURRENTLY IF EXISTS devices_anonymous_seen;
CREATE INDEX CONCURRENTLY IF NOT EXISTS devices_anonymous_seen ON devices (env_id, last_seen_at)
    WHERE subscriber_id IS NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS devices_anonymous_seen;
