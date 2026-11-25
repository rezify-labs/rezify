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
-- They are scoped per service, so one backend cannot claim another's keys in advance.
CREATE TABLE notification_idempotency (
    env_id          uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    service_id      uuid NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    idempotency_key text NOT NULL CHECK (length(idempotency_key) BETWEEN 1 AND 255),
    notification_id uuid NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (env_id, service_id, idempotency_key)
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
-- runs as its owner, the migrating role, so nothing about the caller may steer it:
-- - it takes only a bounded month count and builds every name itself;
-- - search_path holds only pg_catalog and pg_temp (last), so a function the caller
--   planted in public cannot win overload resolution; every table is public.-qualified;
-- - TimeZone and DateStyle are fixed, so the caller's settings cannot shift the bounds;
-- - lock_timeout bounds the ACCESS EXCLUSIVE lock it needs: a long transaction on
--   notifications makes it fail (the scheduler retries hourly, months ahead) instead of
--   queueing every send behind it.
-- +goose StatementBegin
CREATE FUNCTION rezify_ensure_notification_partitions(months_ahead integer) RETURNS integer
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
SET TimeZone = 'UTC'
SET DateStyle = 'ISO, YMD'
SET lock_timeout = '2s'
AS $$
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
                part, to_char(m, 'YYYY-MM-DD HH24:MI:SS') || '+00',
                to_char(m + interval '1 month', 'YYYY-MM-DD HH24:MI:SS') || '+00');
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
GRANT SELECT, INSERT, DELETE ON notification_idempotency, outbox TO rezify_runtime;

-- Leadership for install-wide roles (the scheduler) as a lease row rather than an
-- advisory lock: session-level advisory locks do not survive PgBouncer in transaction
-- mode (spec 7.2), and a lease works through any pooler.
CREATE TABLE leader_leases (
    name       text PRIMARY KEY CHECK (length(name) BETWEEN 1 AND 64),
    holder     uuid NOT NULL,
    expires_at timestamptz NOT NULL
);

GRANT SELECT, INSERT, UPDATE ON leader_leases TO rezify_runtime;

-- +goose Down
REVOKE ALL ON notifications, notification_idempotency, outbox, leader_leases FROM rezify_runtime;
DROP TABLE leader_leases;
DROP FUNCTION rezify_ensure_notification_partitions(integer);
DROP TABLE outbox;
DROP TABLE notification_idempotency;
DROP TABLE notifications;
