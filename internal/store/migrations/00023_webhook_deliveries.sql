-- +goose Up

-- The webhook delivery log (spec 4.1, 7): one row per attempt the sender made, kept 30
-- days. Partitioned by day like deliveries, so retention drops a day instead of
-- deleting rows. No response body and no URL are stored.
CREATE TABLE webhook_deliveries (
    id          uuid NOT NULL,
    env_id      uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    endpoint_id uuid NOT NULL,
    event_id    uuid NOT NULL,
    event_type  text NOT NULL CHECK (event_type IN ('notification.accepted', 'delivery.sent', 'delivery.failed', 'device.invalidated')),
    attempt     integer NOT NULL CHECK (attempt > 0),
    outcome     text NOT NULL CHECK (outcome IN ('delivered', 'failed')),
    status_code integer CHECK (status_code BETWEEN 100 AND 599),
    reason      text NOT NULL DEFAULT '' CHECK (length(reason) <= 100),
    duration_ms integer NOT NULL CHECK (duration_ms >= 0),
    replay      boolean NOT NULL DEFAULT false,
    ts          timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (id, ts)
) PARTITION BY RANGE (ts);

-- An endpoint's log, newest first, in keyset pages; its failures alone, so a page of
-- them never walks the delivered rows.
CREATE INDEX webhook_deliveries_by_endpoint ON webhook_deliveries (env_id, endpoint_id, ts DESC, id DESC);
CREATE INDEX webhook_deliveries_failed ON webhook_deliveries (env_id, endpoint_id, ts DESC, id DESC) WHERE outcome = 'failed';

ALTER TABLE webhook_deliveries ENABLE ROW LEVEL SECURITY;
ALTER TABLE webhook_deliveries FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON webhook_deliveries
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

GRANT SELECT, INSERT ON webhook_deliveries TO rezify_runtime;

-- Partitions are DDL, which the runtime role (it owns nothing) cannot run: these run as
-- their owner, take only a bounded count, and build every name themselves. Each
-- partition forces RLS, and the runtime role reaches rows only through the parent.
-- +goose StatementBegin
CREATE FUNCTION rezify_ensure_webhook_delivery_partitions(days_ahead integer) RETURNS integer
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
SET TimeZone = 'UTC'
SET DateStyle = 'ISO, YMD'
SET lock_timeout = '2s'
AS $$
DECLARE
    first_day timestamp := date_trunc('day', now() AT TIME ZONE 'UTC');
    d         timestamp;
    part      text;
    created   integer := 0;
BEGIN
    IF days_ahead IS NULL OR days_ahead < 0 OR days_ahead > 31 THEN
        RAISE EXCEPTION 'days_ahead must be between 0 and 31';
    END IF;
    PERFORM pg_advisory_xact_lock(hashtext('rezify_ensure_webhook_delivery_partitions'));
    FOR i IN 0..days_ahead LOOP
        d := first_day + make_interval(days => i);
        part := 'webhook_deliveries_' || to_char(d, 'YYYY_MM_DD');
        IF to_regclass('public.' || part) IS NULL THEN
            EXECUTE format(
                'CREATE TABLE public.%I PARTITION OF public.webhook_deliveries FOR VALUES FROM (%L) TO (%L)',
                part, to_char(d, 'YYYY-MM-DD HH24:MI:SS') || '+00',
                to_char(d + interval '1 day', 'YYYY-MM-DD HH24:MI:SS') || '+00');
            EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY', part);
            EXECUTE format('ALTER TABLE public.%I FORCE ROW LEVEL SECURITY', part);
            created := created + 1;
        END IF;
    END LOOP;
    RETURN created;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION rezify_drop_old_webhook_delivery_partitions(keep_days integer) RETURNS integer
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
SET TimeZone = 'UTC'
SET lock_timeout = '2s'
AS $$
DECLARE
    cutoff  date := (now() AT TIME ZONE 'UTC')::date - keep_days;
    r       record;
    dropped integer := 0;
BEGIN
    IF keep_days IS NULL OR keep_days < 7 OR keep_days > 3650 THEN
        RAISE EXCEPTION 'keep_days must be between 7 and 3650';
    END IF;
    PERFORM pg_advisory_xact_lock(hashtext('rezify_ensure_webhook_delivery_partitions'));
    FOR r IN
        SELECT c.relname FROM pg_inherits i
        JOIN pg_class c ON c.oid = i.inhrelid
        WHERE i.inhparent = 'public.webhook_deliveries'::regclass
          AND c.relname ~ '^webhook_deliveries_[0-9]{4}_[0-9]{2}_[0-9]{2}$'
    LOOP
        IF to_date(substr(r.relname, 20), 'YYYY_MM_DD') < cutoff THEN
            EXECUTE format('DROP TABLE public.%I', r.relname);
            dropped := dropped + 1;
        END IF;
    END LOOP;
    RETURN dropped;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION rezify_ensure_webhook_delivery_partitions(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION rezify_ensure_webhook_delivery_partitions(integer) TO rezify_runtime;
REVOKE ALL ON FUNCTION rezify_drop_old_webhook_delivery_partitions(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION rezify_drop_old_webhook_delivery_partitions(integer) TO rezify_runtime;

-- Today and a week ahead exist from the start; the scheduler keeps them ahead.
SELECT rezify_ensure_webhook_delivery_partitions(7);

-- +goose Down
DROP FUNCTION rezify_drop_old_webhook_delivery_partitions(integer);
DROP FUNCTION rezify_ensure_webhook_delivery_partitions(integer);
DROP TABLE webhook_deliveries;
