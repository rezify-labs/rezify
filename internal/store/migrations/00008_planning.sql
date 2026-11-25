-- +goose Up

-- Planning state (spec 5.3). A planner claims a notification with a lease, so two plan
-- jobs for one notification (possible: the queue is at-least-once) never both fan out,
-- and a planner that dies is replaced once its lease expires. The cursor makes planning
-- resumable: batches cover (plan_cursor, plan_upper] in subscriber id order, and
-- plan_seq is the next batch's number. plan_upper is fixed when planning starts, so the
-- audience is the subscribers that existed then (ids are time-ordered UUIDv7).
ALTER TABLE notifications
    ADD COLUMN planner_id    uuid,
    ADD COLUMN planner_until timestamptz,
    ADD COLUMN plan_cursor   uuid,
    ADD COLUMN plan_upper    uuid,
    ADD COLUMN plan_seq      integer NOT NULL DEFAULT 0 CHECK (plan_seq >= 0),
    ADD COLUMN planned_at    timestamptz;

-- Keyset pagination over one environment's subscribers.
CREATE INDEX subscribers_by_env_id ON subscribers (env_id, id);

-- +goose Down
DROP INDEX subscribers_by_env_id;
ALTER TABLE notifications
    DROP COLUMN planner_id,
    DROP COLUMN planner_until,
    DROP COLUMN plan_cursor,
    DROP COLUMN plan_upper,
    DROP COLUMN plan_seq,
    DROP COLUMN planned_at;
