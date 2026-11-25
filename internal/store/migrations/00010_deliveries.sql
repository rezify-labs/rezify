-- +goose Up

-- One row per device a notification was sent to, written by the provider workers once
-- the outcome is known (spec 5.7). Partitioned by day: deliveries are kept 30 days by
-- default and old days are dropped whole.
CREATE TABLE deliveries (
    id                  uuid NOT NULL,
    env_id              uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    notification_id     uuid NOT NULL,
    batch               integer NOT NULL,
    subscriber_id       uuid NOT NULL,
    device_id           uuid NOT NULL,
    provider            text NOT NULL CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms')),
    -- sent: the provider accepted it; invalid: the device is gone (deactivated);
    -- failed: the provider refused it, retries ran out, or it could not be sent at all.
    status              text NOT NULL CHECK (status IN ('sent', 'invalid', 'failed')),
    error_class         text CHECK (error_class IN ('retry_exhausted', 'bad_request', 'credential', 'no_credential', 'no_provider', 'internal')),
    provider_message_id text CHECK (length(provider_message_id) <= 512),
    attempts            integer NOT NULL,
    ts                  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (id, ts)
) PARTITION BY RANGE (ts);

-- Counting a notification's outcomes is an index-only scan.
CREATE INDEX deliveries_by_notification ON deliveries (env_id, notification_id, status);

ALTER TABLE deliveries ENABLE ROW LEVEL SECURITY;
ALTER TABLE deliveries FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON deliveries
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

-- Daily partitions, made the way notification partitions are (00007): the function runs
-- as its owner, takes only a bounded day count, fixes search_path, TimeZone and
-- DateStyle, builds UTC bounds itself and gives up quickly on a locked table.
-- +goose StatementBegin
CREATE FUNCTION rezify_ensure_delivery_partitions(days_ahead integer) RETURNS integer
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
    PERFORM pg_advisory_xact_lock(hashtext('rezify_ensure_delivery_partitions'));
    FOR i IN 0..days_ahead LOOP
        d := first_day + make_interval(days => i);
        part := 'deliveries_' || to_char(d, 'YYYY_MM_DD');
        IF to_regclass('public.' || part) IS NULL THEN
            EXECUTE format(
                'CREATE TABLE public.%I PARTITION OF public.deliveries FOR VALUES FROM (%L) TO (%L)',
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

-- Retention: drops whole days older than keep_days. Only partitions this migration's
-- naming makes (deliveries_YYYY_MM_DD) are considered, by parsing their names. The
-- runtime role may call it, so it can never drop the last week: a caller abusing it
-- cannot erase recent delivery history.
-- +goose StatementBegin
CREATE FUNCTION rezify_drop_old_delivery_partitions(keep_days integer) RETURNS integer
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
    PERFORM pg_advisory_xact_lock(hashtext('rezify_ensure_delivery_partitions'));
    FOR r IN
        SELECT c.relname FROM pg_inherits i
        JOIN pg_class c ON c.oid = i.inhrelid
        WHERE i.inhparent = 'public.deliveries'::regclass
          AND c.relname ~ '^deliveries_[0-9]{4}_[0-9]{2}_[0-9]{2}$'
    LOOP
        IF to_date(substr(r.relname, 12), 'YYYY_MM_DD') < cutoff THEN
            EXECUTE format('DROP TABLE public.%I', r.relname);
            dropped := dropped + 1;
        END IF;
    END LOOP;
    RETURN dropped;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION rezify_drop_old_delivery_partitions(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION rezify_drop_old_delivery_partitions(integer) TO rezify_runtime;

REVOKE ALL ON FUNCTION rezify_ensure_delivery_partitions(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION rezify_ensure_delivery_partitions(integer) TO rezify_runtime;

SELECT rezify_ensure_delivery_partitions(7);

-- Outcomes are written once and never changed; old days are dropped whole.
GRANT SELECT, INSERT ON deliveries TO rezify_runtime;

-- +goose Down
REVOKE ALL ON deliveries FROM rezify_runtime;
DROP FUNCTION rezify_drop_old_delivery_partitions(integer);
DROP FUNCTION rezify_ensure_delivery_partitions(integer);
DROP TABLE deliveries;
