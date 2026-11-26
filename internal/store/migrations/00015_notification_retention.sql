-- +goose Up

-- Retention for notifications: drops whole months older than keep_months, the way old
-- delivery days are dropped (00010). Only partitions named by
-- rezify_ensure_notification_partitions (notifications_YYYY_MM) and attached to
-- notifications are considered. The runtime role may call it, so it never drops the
-- last two months: longer than a plan can stall (7 days) and than deliveries are kept
-- by default (30 days), so nothing still in flight or counted is dropped.
-- +goose StatementBegin
CREATE FUNCTION rezify_drop_old_notification_partitions(keep_months integer) RETURNS integer
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
SET TimeZone = 'UTC'
SET lock_timeout = '2s'
AS $$
DECLARE
    cutoff  date;
    r       record;
    dropped integer := 0;
BEGIN
    IF keep_months IS NULL OR keep_months < 2 OR keep_months > 120 THEN
        RAISE EXCEPTION 'keep_months must be between 2 and 120';
    END IF;
    cutoff := (date_trunc('month', now() AT TIME ZONE 'UTC') - make_interval(months => keep_months))::date;
    PERFORM pg_advisory_xact_lock(hashtext('rezify_ensure_notification_partitions'));
    FOR r IN
        SELECT c.relname FROM pg_inherits i
        JOIN pg_class c ON c.oid = i.inhrelid
        WHERE i.inhparent = 'public.notifications'::regclass
          AND c.relname ~ '^notifications_[0-9]{4}_(0[1-9]|1[0-2])$'
    LOOP
        IF to_date(substr(r.relname, 15), 'YYYY_MM') < cutoff THEN
            EXECUTE format('DROP TABLE public.%I', r.relname);
            dropped := dropped + 1;
        END IF;
    END LOOP;
    RETURN dropped;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION rezify_drop_old_notification_partitions(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION rezify_drop_old_notification_partitions(integer) TO rezify_runtime;

-- +goose Down
DROP FUNCTION rezify_drop_old_notification_partitions(integer);
