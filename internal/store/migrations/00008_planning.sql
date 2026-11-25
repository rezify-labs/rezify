-- +goose Up

-- Planning state (spec 5.3). A planner claims a notification with a lease held by one
-- delivery of a plan job, so two plan jobs (possible: the queue is at-least-once) never
-- both fan out. Planning is resumable: batches cover (plan_cursor, plan_upper] in
-- subscriber id order, plan_seq is the next batch's number, and plan_pending holds the
-- end of the batch being queued, written before it is queued so a resumed planner
-- queues exactly the same range. plan_upper is fixed when planning starts, so the
-- audience is the subscribers that existed then (ids are time-ordered UUIDv7).
-- No CHECKs: validating one would scan every partition under an exclusive lock.
ALTER TABLE notifications
    ADD COLUMN planner_id    uuid,
    ADD COLUMN planner_until timestamptz,
    ADD COLUMN plan_cursor   uuid,
    ADD COLUMN plan_upper    uuid,
    ADD COLUMN plan_pending  uuid,
    ADD COLUMN plan_seq      integer NOT NULL DEFAULT 0,
    ADD COLUMN planned_at    timestamptz;

-- The scheduler's backstop finds notifications whose planning stalled (spec 8: no
-- accepted notification is lost).
CREATE INDEX notifications_unplanned ON notifications (env_id, created_at)
    WHERE status IN ('accepted', 'planning');

-- +goose Down
DROP INDEX notifications_unplanned;
ALTER TABLE notifications
    DROP COLUMN planner_id,
    DROP COLUMN planner_until,
    DROP COLUMN plan_cursor,
    DROP COLUMN plan_upper,
    DROP COLUMN plan_pending,
    DROP COLUMN plan_seq,
    DROP COLUMN planned_at;
