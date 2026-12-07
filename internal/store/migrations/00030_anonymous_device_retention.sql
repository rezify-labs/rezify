-- +goose NO TRANSACTION
-- +goose Up

-- Anonymous devices not seen for 90 days are deleted by maintenance (v1.0 review: the
-- public app key alone can add them, and nothing else bounded them). The index holds only
-- those rows, so the sweep never reads identified devices. Built concurrently so device
-- writes continue; an interrupted build leaves an invalid index, dropped first so a rerun
-- builds it again.
DROP INDEX CONCURRENTLY IF EXISTS devices_anonymous_seen;
CREATE INDEX CONCURRENTLY IF NOT EXISTS devices_anonymous_seen ON devices (env_id, last_seen_at)
    WHERE subscriber_id IS NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS devices_anonymous_seen;
