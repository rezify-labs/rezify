-- +goose Up

-- An accepted notification (spec 5.1). Partitioned by month so old months are dropped
-- whole instead of deleted row by row. The id is a UUIDv7 and created_at is the time
-- inside it, so a lookup by id knows its partition.
CREATE TABLE notifications (
    id              uuid NOT NULL,
    env_id          uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    service_id      uuid REFERENCES services (id) ON DELETE SET NULL,
    api_key_id      uuid,
    lane            text NOT NULL CHECK (lane IN ('transactional', 'bulk')),
    audience        jsonb NOT NULL CHECK (jsonb_typeof(audience) = 'object' AND octet_length(audience::text) <= 65536),
    content         jsonb NOT NULL CHECK (jsonb_typeof(content) = 'object' AND octet_length(content::text) <= 262144),
    status          text NOT NULL DEFAULT 'accepted' CHECK (status IN ('accepted', 'planning', 'planned', 'failed', 'cancelled')),
    idempotency_key text CHECK (length(idempotency_key) BETWEEN 1 AND 255),
    created_at      timestamptz NOT NULL,
    PRIMARY KEY (id, created_at)
) PARTITION BY RANGE (created_at);

CREATE INDEX notifications_by_env ON notifications (env_id, created_at DESC);

ALTER TABLE notifications ENABLE ROW LEVEL SECURITY;
ALTER TABLE notifications FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON notifications
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

-- A unique constraint on a partitioned table must include the partition key, so the
-- idempotency key (spec 5.1) lives in its own table. Keys are kept at least 24 hours.
CREATE TABLE notification_idempotency (
    env_id          uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    idempotency_key text NOT NULL CHECK (length(idempotency_key) BETWEEN 1 AND 255),
    notification_id uuid NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (env_id, idempotency_key)
);

CREATE INDEX notification_idempotency_age ON notification_idempotency (env_id, created_at);

ALTER TABLE notification_idempotency ENABLE ROW LEVEL SECURITY;
ALTER TABLE notification_idempotency FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON notification_idempotency
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

-- Notifications whose plan job may not have been queued yet. Written in the same
-- transaction as the notification and deleted once the job is queued; the scheduler
-- re-queues rows older than 10 seconds. Install-wide like audit_log: the sweeper works
-- across environments, and a row holds only ids, a lane and times.
CREATE TABLE outbox (
    notification_id         uuid PRIMARY KEY,
    env_id                  uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    lane                    text NOT NULL CHECK (lane IN ('transactional', 'bulk')),
    notification_created_at timestamptz NOT NULL,
    created_at              timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX outbox_age ON outbox (created_at);

-- Partitions are DDL, which the runtime role (it owns nothing) cannot run. This function
-- runs as its owner, the migrating role. It takes only a bounded month count, builds
-- every name itself, and fixes its search_path, so a caller cannot steer it.
-- +goose StatementBegin
CREATE FUNCTION rezify_ensure_notification_partitions(months_ahead integer) RETURNS integer
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public AS $$
DECLARE
    first_month timestamp := date_trunc('month', now() AT TIME ZONE 'UTC');
    m           timestamp;
    part        text;
    created     integer := 0;
BEGIN
    IF months_ahead IS NULL OR months_ahead < 0 OR months_ahead > 12 THEN
        RAISE EXCEPTION 'months_ahead must be between 0 and 12';
    END IF;
    PERFORM pg_advisory_xact_lock(hashtext('rezify_ensure_notification_partitions'));
    FOR i IN 0..months_ahead LOOP
        m := first_month + make_interval(months => i);
        part := 'notifications_' || to_char(m, 'YYYY_MM');
        IF to_regclass('public.' || part) IS NULL THEN
            EXECUTE format(
                'CREATE TABLE public.%I PARTITION OF public.notifications FOR VALUES FROM (%L) TO (%L)',
                part, (m AT TIME ZONE 'UTC'), ((m + interval '1 month') AT TIME ZONE 'UTC'));
            -- Reached only through the parent; refuse direct access outright.
            EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY', part);
            EXECUTE format('ALTER TABLE public.%I FORCE ROW LEVEL SECURITY', part);
            created := created + 1;
        END IF;
    END LOOP;
    RETURN created;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION rezify_ensure_notification_partitions(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION rezify_ensure_notification_partitions(integer) TO rezify_runtime;

SELECT rezify_ensure_notification_partitions(3);

-- Notifications are never deleted row by row (old partitions are dropped), so no DELETE.
GRANT SELECT, INSERT, UPDATE ON notifications TO rezify_runtime;
GRANT SELECT, INSERT, DELETE ON notification_idempotency TO rezify_runtime;
-- UPDATE only because the sweeper locks rows with FOR UPDATE SKIP LOCKED.
GRANT SELECT, INSERT, UPDATE, DELETE ON outbox TO rezify_runtime;

-- +goose Down
REVOKE ALL ON notifications, notification_idempotency, outbox FROM rezify_runtime;
DROP FUNCTION rezify_ensure_notification_partitions(integer);
DROP TABLE outbox;
DROP TABLE notification_idempotency;
DROP TABLE notifications;
