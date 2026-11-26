-- +goose Up

-- A list of subscribers is one batch, so the API plans it itself: the notification is
-- stored planned, and its outbox row holds the batch job instead of a plan job. The
-- 1.8 load tests found the planner's lease and three writes held transactional sends
-- back by seconds. Old rows keep kind 'plan' (the default, a metadata-only change) and
-- go through the planner as before; the check is NOT VALID, so nothing is scanned.
--
-- Upgrade order: schedulers and planners before APIs. An old scheduler would re-queue a
-- batch row as a plan job, which an old planner drops for a notification already
-- planned, and that list notification would be lost.
SET LOCAL lock_timeout = '5s'; -- outbox is on every send's path: never queue them behind this
ALTER TABLE outbox
    ADD COLUMN kind text NOT NULL DEFAULT 'plan',
    ADD CONSTRAINT outbox_kind_check CHECK (kind IN ('plan', 'batch')) NOT VALID;

-- +goose Down
-- A batch row's notification is already planned: older code would drop it. Refuse while
-- any is pending; they clear within seconds once the APIs run the older version.
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM outbox WHERE kind = 'batch') THEN
        RAISE EXCEPTION 'outbox holds batch jobs for planned notifications; run the older APIs until it empties, then migrate down';
    END IF;
END
$$;
-- +goose StatementEnd
ALTER TABLE outbox DROP COLUMN kind;
