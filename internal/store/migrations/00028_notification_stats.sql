-- +goose Up

-- Each notification's outcomes, for the dashboard's notification list. Written in the
-- same statements as the deliveries (InsertDeliveries) and the opens (RecordOpen), so a
-- page of the list reads a few rows per notification instead of counting its deliveries.
-- Each statement adds to one of 8 shards, chosen by the clock, so the workers of one
-- large send rarely wait on the same row. Kept as long as notifications (scheduler
-- maintenance, by the time inside the UUIDv7 id).
CREATE TABLE notification_stats (
    env_id          uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    notification_id uuid NOT NULL,
    status          text NOT NULL CHECK (status IN ('sent', 'invalid', 'failed', 'replaced', 'skipped', 'opened')),
    shard           smallint NOT NULL CHECK (shard BETWEEN 0 AND 7),
    n               bigint NOT NULL CHECK (n >= 0),
    PRIMARY KEY (env_id, notification_id, status, shard)
);

ALTER TABLE notification_stats ENABLE ROW LEVEL SECURITY;
ALTER TABLE notification_stats FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON notification_stats
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

GRANT SELECT, INSERT, UPDATE, DELETE ON notification_stats TO rezify_runtime;

-- Count what is already recorded (deliveries are kept 30 days, opens 90), one environment
-- at a time under its own RLS scope, so nothing is locked beyond the rows read.
-- +goose StatementBegin
DO $$
DECLARE e uuid;
BEGIN
    FOR e IN SELECT id FROM environments LOOP
        PERFORM set_config('rezify.env_id', e::text, true);
        INSERT INTO notification_stats (env_id, notification_id, status, shard, n)
        SELECT env_id, notification_id, status, 0, count(*) FROM deliveries WHERE env_id = e GROUP BY 1, 2, 3;
        INSERT INTO notification_stats (env_id, notification_id, status, shard, n)
        SELECT env_id, notification_id, 'opened', 0, count(*) FROM delivery_opens WHERE env_id = e GROUP BY 1, 2;
    END LOOP;
    PERFORM set_config('rezify.env_id', '', true);
END $$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE notification_stats;
