-- +goose Up

-- UnifiedPush (de-Googled phones): the app chooses its push server, so a device token
-- names a URL Rezify's servers will POST to. Rezify sends only to push servers an admin
-- has reviewed and allowed, listed here. The list is install-wide: a push server is
-- infrastructure the company trusts, not one environment's data. Empty means off.
-- At most 188 characters, so "push_server:" + host fits the audit log's target.
CREATE TABLE push_servers (
    host       text PRIMARY KEY CHECK (host ~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+(:[1-9][0-9]{0,4})?$' AND length(host) <= 188),
    note       text NOT NULL DEFAULT '' CHECK (length(note) <= 500),
    added_by   text NOT NULL CHECK (length(added_by) BETWEEN 1 AND 200),
    added_at   timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT, INSERT, UPDATE, DELETE ON push_servers TO rezify_runtime;

-- Nothing here scans a table: the widened checks are NOT VALID (old rows satisfy the
-- narrower ones) and new rows are checked.
ALTER TABLE devices DROP CONSTRAINT devices_provider_check;
ALTER TABLE devices ADD CONSTRAINT devices_provider_check
    CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms', 'xiaomi', 'oppo', 'vivo', 'honor', 'unifiedpush')) NOT VALID;
ALTER TABLE deliveries DROP CONSTRAINT deliveries_provider_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_provider_check
    CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms', 'xiaomi', 'oppo', 'vivo', 'honor', 'unifiedpush')) NOT VALID;
ALTER TABLE provider_credentials DROP CONSTRAINT provider_credentials_provider_check;
ALTER TABLE provider_credentials ADD CONSTRAINT provider_credentials_provider_check
    CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms', 'xiaomi', 'oppo', 'vivo', 'honor', 'unifiedpush')) NOT VALID;

-- +goose Down
ALTER TABLE provider_credentials DROP CONSTRAINT provider_credentials_provider_check;
ALTER TABLE provider_credentials ADD CONSTRAINT provider_credentials_provider_check
    CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms', 'xiaomi', 'oppo', 'vivo', 'honor')) NOT VALID;
ALTER TABLE deliveries DROP CONSTRAINT deliveries_provider_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_provider_check
    CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms', 'xiaomi', 'oppo', 'vivo', 'honor')) NOT VALID;
ALTER TABLE devices DROP CONSTRAINT devices_provider_check;
ALTER TABLE devices ADD CONSTRAINT devices_provider_check
    CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms', 'xiaomi', 'oppo', 'vivo', 'honor')) NOT VALID;
DROP TABLE push_servers;
