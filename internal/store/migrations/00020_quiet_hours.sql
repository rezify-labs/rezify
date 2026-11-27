-- +goose Up

-- Quiet hours (spec 5.4 step 2): minutes after local midnight in the subscriber's
-- timezone; start after end crosses midnight. Both or neither, never equal. The checks
-- are NOT VALID: subscribers can be millions of rows, the new columns are all NULL, and
-- goose holds the lock until commit, so nothing here may scan it.
SET LOCAL lock_timeout = '5s'; -- subscribers are on every send's path: never queue them behind this
ALTER TABLE subscribers
    ADD COLUMN quiet_start smallint,
    ADD COLUMN quiet_end smallint,
    ADD CONSTRAINT subscribers_quiet_check CHECK (
        (quiet_start IS NULL) = (quiet_end IS NULL)
        AND (quiet_start IS NULL OR (quiet_start BETWEEN 0 AND 1439 AND quiet_end BETWEEN 0 AND 1439 AND quiet_start <> quiet_end))
    ) NOT VALID;

-- Bulk sends held for subscribers in their quiet hours (spec 5.6): one row per
-- notification, batch and due minute, holding at most a batch's 1,000 subscribers. The
-- scheduler stamps released_at when it queues a row's batch job; the worker deletes the
-- row once sent. A row released long ago and still here is released again.
CREATE TABLE held_sends (
    id                      uuid PRIMARY KEY,
    env_id                  uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    notification_id         uuid NOT NULL,
    notification_created_at timestamptz NOT NULL,
    seq                     integer NOT NULL CHECK (seq >= 0),
    due_at                  timestamptz NOT NULL,
    subscriber_ids          uuid[] NOT NULL CHECK (cardinality(subscriber_ids) BETWEEN 1 AND 1000),
    released_at             timestamptz,
    created_at              timestamptz NOT NULL DEFAULT now(),
    UNIQUE (env_id, notification_id, seq, due_at)
);

-- The scheduler asks each environment for its due rows.
CREATE INDEX held_sends_due ON held_sends (env_id, due_at);

ALTER TABLE held_sends ENABLE ROW LEVEL SECURITY;
ALTER TABLE held_sends FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON held_sends
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

GRANT SELECT, INSERT, UPDATE, DELETE ON held_sends TO rezify_runtime;

-- +goose Down
DROP TABLE held_sends;
SET LOCAL lock_timeout = '5s';
ALTER TABLE subscribers DROP CONSTRAINT subscribers_quiet_check, DROP COLUMN quiet_end, DROP COLUMN quiet_start;
