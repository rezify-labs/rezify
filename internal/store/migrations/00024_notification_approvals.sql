-- +goose Up

-- Production sends from the dashboard wait for a second member (dashboard spec,
-- section 2). The notification is stored as pending_approval with no outbox row, so
-- nothing plans it; approval moves it on and writes the outbox row in one transaction.
-- The new statuses widen the check NOT VALID: existing rows satisfy the narrower one,
-- and nothing here may scan the notifications partitions.
SET LOCAL lock_timeout = '5s'; -- notifications are on every send's path
ALTER TABLE notifications DROP CONSTRAINT notifications_status_check;
ALTER TABLE notifications ADD CONSTRAINT notifications_status_check
    CHECK (status IN ('accepted', 'planning', 'planned', 'failed', 'cancelled', 'pending_approval', 'rejected', 'expired')) NOT VALID;

-- One row per held send: who asked, and the decision once made, kept 30 days after it.
-- Small, so the pending list never touches the notifications partitions' indexes.
CREATE TABLE notification_approvals (
    notification_id         uuid PRIMARY KEY,
    env_id                  uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    notification_created_at timestamptz NOT NULL,
    requested_by            uuid NOT NULL,
    decision                text CHECK (decision IN ('approved', 'rejected', 'expired')),
    decided_by              uuid,
    decided_at              timestamptz,
    created_at              timestamptz NOT NULL DEFAULT now(),
    CHECK ((decision IS NULL) = (decided_at IS NULL))
);

CREATE INDEX notification_approvals_pending ON notification_approvals (env_id, created_at) WHERE decision IS NULL;

ALTER TABLE notification_approvals ENABLE ROW LEVEL SECURITY;
ALTER TABLE notification_approvals FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON notification_approvals
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

GRANT SELECT, INSERT, UPDATE, DELETE ON notification_approvals TO rezify_runtime;

-- +goose Down
DROP TABLE notification_approvals;
SET LOCAL lock_timeout = '5s';
ALTER TABLE notifications DROP CONSTRAINT notifications_status_check;
ALTER TABLE notifications ADD CONSTRAINT notifications_status_check
    CHECK (status IN ('accepted', 'planning', 'planned', 'failed', 'cancelled')) NOT VALID;
