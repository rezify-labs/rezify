-- +goose Up

-- In-app inbox items (Phase 4): one small row per subscriber, pointing at the
-- notification, whose content is read from it. created_at is the notification's, so a
-- batch delivered twice inserts nothing new and an item lives in its notification's
-- month. Kept as long as notifications, dropped by month.
--
-- No foreign keys: an inserting broadcast would lock (and rewrite) every subscriber row.
-- Deleting a subscriber must delete its items.
CREATE TABLE inbox_items (
    env_id          uuid NOT NULL,
    subscriber_id   uuid NOT NULL,
    notification_id uuid NOT NULL,
    created_at      timestamptz NOT NULL,
    read_at         timestamptz,
    archived_at     timestamptz,
    PRIMARY KEY (env_id, subscriber_id, created_at, notification_id)
) PARTITION BY RANGE (created_at);

-- The unread count and the unread view.
CREATE INDEX inbox_items_unread ON inbox_items (env_id, subscriber_id, created_at, notification_id)
    WHERE read_at IS NULL AND archived_at IS NULL;

ALTER TABLE inbox_items ENABLE ROW LEVEL SECURITY;
ALTER TABLE inbox_items FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON inbox_items
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

GRANT SELECT, INSERT, UPDATE, DELETE ON inbox_items TO rezify_runtime;

-- Monthly partitions, made and dropped the way notifications' are (00007, 00015).
-- +goose StatementBegin
CREATE FUNCTION rezify_ensure_inbox_partitions(months_ahead integer) RETURNS integer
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
    PERFORM pg_advisory_xact_lock(hashtext('rezify_ensure_inbox_partitions'));
    FOR i IN 0..months_ahead LOOP
        m := first_month + make_interval(months => i);
        part := 'inbox_items_' || to_char(m, 'YYYY_MM');
        IF to_regclass('public.' || part) IS NULL THEN
            EXECUTE format(
                'CREATE TABLE public.%I PARTITION OF public.inbox_items FOR VALUES FROM (%L) TO (%L)',
                part, to_char(m, 'YYYY-MM-DD HH24:MI:SS') || '+00',
                to_char(m + interval '1 month', 'YYYY-MM-DD HH24:MI:SS') || '+00');
            EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY', part);
            EXECUTE format('ALTER TABLE public.%I FORCE ROW LEVEL SECURITY', part);
            created := created + 1;
        END IF;
    END LOOP;
    RETURN created;
END
$$;

CREATE FUNCTION rezify_drop_old_inbox_partitions(keep_months integer) RETURNS integer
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
    PERFORM pg_advisory_xact_lock(hashtext('rezify_ensure_inbox_partitions'));
    FOR r IN
        SELECT c.relname FROM pg_inherits i
        JOIN pg_class c ON c.oid = i.inhrelid
        WHERE i.inhparent = 'public.inbox_items'::regclass
          AND c.relname ~ '^inbox_items_[0-9]{4}_(0[1-9]|1[0-2])$'
    LOOP
        IF to_date(substr(r.relname, 13), 'YYYY_MM') < cutoff THEN
            EXECUTE format('DROP TABLE public.%I', r.relname);
            dropped := dropped + 1;
        END IF;
    END LOOP;
    RETURN dropped;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION rezify_ensure_inbox_partitions(integer), rezify_drop_old_inbox_partitions(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION rezify_ensure_inbox_partitions(integer), rezify_drop_old_inbox_partitions(integer) TO rezify_runtime;

SELECT rezify_ensure_inbox_partitions(3);

-- A workflow's sends also go to the inbox.
ALTER TABLE workflows ADD COLUMN inbox boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE workflows DROP COLUMN inbox;
DROP FUNCTION rezify_drop_old_inbox_partitions(integer);
DROP FUNCTION rezify_ensure_inbox_partitions(integer);
DROP TABLE inbox_items;
