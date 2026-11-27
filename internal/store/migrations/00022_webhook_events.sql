-- +goose Up

-- Events for webhooks (spec 4.1), written in the transaction that writes what they
-- describe, and only when an enabled endpoint of the environment wants the type. body
-- is the exact JSON sent, so a signature and a replay (2.2c) cover the same bytes. The
-- scheduler claims an event (dispatched_at, a lease), queues a job per subscribed
-- endpoint, then sets queued; a claim that never got that far (a crash) is taken again
-- once its lease is old.
CREATE TABLE webhook_events (
    id            uuid PRIMARY KEY,
    env_id        uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    type          text NOT NULL CHECK (type IN ('notification.accepted', 'delivery.sent', 'delivery.failed', 'device.invalidated')),
    body          text NOT NULL CHECK (octet_length(body) <= 524288),
    created_at    timestamptz NOT NULL DEFAULT now(),
    dispatched_at timestamptz,
    queued        boolean NOT NULL DEFAULT false
);

-- The dispatcher's queue, and retention by age per environment.
CREATE INDEX webhook_events_unqueued ON webhook_events (env_id, created_at) WHERE NOT queued;
CREATE INDEX webhook_events_age ON webhook_events (env_id, created_at);

ALTER TABLE webhook_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE webhook_events FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON webhook_events
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

GRANT SELECT, INSERT, UPDATE, DELETE ON webhook_events TO rezify_runtime;

-- The last failed attempt: "failing for 3 days" restarts after a quiet spell longer
-- than the retry window, instead of a single failure then disabling the endpoint.
ALTER TABLE webhook_endpoints ADD COLUMN last_failure_at timestamptz;

-- +goose Down
ALTER TABLE webhook_endpoints DROP COLUMN last_failure_at;
DROP TABLE webhook_events;
