-- +goose Up

-- Opens reported by the SDKs (Phase 3.1): one per device and notification. The
-- environment's active device is the reporter; the notification is at most 30 days old
-- when it is recorded. Kept 90 days (scheduler maintenance, by opened_at).
CREATE TABLE delivery_opens (
    env_id          uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    notification_id uuid NOT NULL,
    device_id       uuid NOT NULL,
    subscriber_id   uuid,
    opened_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (env_id, notification_id, device_id)
);

CREATE INDEX delivery_opens_by_time ON delivery_opens (env_id, opened_at);

ALTER TABLE delivery_opens ENABLE ROW LEVEL SECURITY;
ALTER TABLE delivery_opens FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON delivery_opens
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

GRANT SELECT, INSERT, DELETE ON delivery_opens TO rezify_runtime;

-- delivery.opened joins the webhook event types. Widened NOT VALID where the table may
-- be large: existing rows satisfy the narrower check, so nothing is scanned.
ALTER TABLE webhook_endpoints DROP CONSTRAINT webhook_endpoints_events_check;
ALTER TABLE webhook_endpoints ADD CONSTRAINT webhook_endpoints_events_check
    CHECK (cardinality(events) BETWEEN 1 AND 5
        AND events <@ ARRAY['notification.accepted', 'delivery.sent', 'delivery.failed', 'device.invalidated', 'delivery.opened']);

ALTER TABLE webhook_events DROP CONSTRAINT webhook_events_type_check;
ALTER TABLE webhook_events ADD CONSTRAINT webhook_events_type_check
    CHECK (type IN ('notification.accepted', 'delivery.sent', 'delivery.failed', 'device.invalidated', 'delivery.opened')) NOT VALID;

ALTER TABLE webhook_deliveries DROP CONSTRAINT webhook_deliveries_event_type_check;
ALTER TABLE webhook_deliveries ADD CONSTRAINT webhook_deliveries_event_type_check
    CHECK (event_type IN ('notification.accepted', 'delivery.sent', 'delivery.failed', 'device.invalidated', 'delivery.opened')) NOT VALID;

-- +goose Down
-- Forced RLS hides every row from the owner too; lift it for the cleanup.
ALTER TABLE webhook_deliveries NO FORCE ROW LEVEL SECURITY;
ALTER TABLE webhook_events NO FORCE ROW LEVEL SECURITY;
ALTER TABLE webhook_endpoints NO FORCE ROW LEVEL SECURITY;
DELETE FROM webhook_deliveries WHERE event_type = 'delivery.opened';
ALTER TABLE webhook_deliveries DROP CONSTRAINT webhook_deliveries_event_type_check;
ALTER TABLE webhook_deliveries ADD CONSTRAINT webhook_deliveries_event_type_check
    CHECK (event_type IN ('notification.accepted', 'delivery.sent', 'delivery.failed', 'device.invalidated')) NOT VALID;
DELETE FROM webhook_events WHERE type = 'delivery.opened';
ALTER TABLE webhook_events DROP CONSTRAINT webhook_events_type_check;
ALTER TABLE webhook_events ADD CONSTRAINT webhook_events_type_check
    CHECK (type IN ('notification.accepted', 'delivery.sent', 'delivery.failed', 'device.invalidated')) NOT VALID;
DELETE FROM webhook_endpoints WHERE events = ARRAY['delivery.opened'];
UPDATE webhook_endpoints SET events = array_remove(events, 'delivery.opened') WHERE 'delivery.opened' = ANY(events);
ALTER TABLE webhook_endpoints DROP CONSTRAINT webhook_endpoints_events_check;
ALTER TABLE webhook_endpoints ADD CONSTRAINT webhook_endpoints_events_check
    CHECK (cardinality(events) BETWEEN 1 AND 4
        AND events <@ ARRAY['notification.accepted', 'delivery.sent', 'delivery.failed', 'device.invalidated']);
ALTER TABLE webhook_deliveries FORCE ROW LEVEL SECURITY;
ALTER TABLE webhook_events FORCE ROW LEVEL SECURITY;
ALTER TABLE webhook_endpoints FORCE ROW LEVEL SECURITY;
DROP TABLE delivery_opens;
