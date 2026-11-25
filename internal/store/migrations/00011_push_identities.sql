-- +goose Up

-- One phone can hold several push identities: on a Xiaomi phone both an FCM token and
-- a MiPush token, on a Huawei phone with Google both FCM and HMS (spec 5.4 step 5). The
-- app sends the same installation_id with each, and the batch worker sends through one
-- identity, keeping the others as fallback.
ALTER TABLE devices ADD COLUMN installation_id text CHECK (length(installation_id) BETWEEN 1 AND 128);

-- Chinese OEM push services join the providers. Their workers come later; until then a
-- phone registered with one of them is reached through its other identities.
-- The new checks only widen the old ones, and are added NOT VALID so a large table is
-- not scanned under an exclusive lock; VALIDATE scans while writes continue.
ALTER TABLE devices DROP CONSTRAINT devices_provider_check;
ALTER TABLE devices ADD CONSTRAINT devices_provider_check
    CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms', 'xiaomi', 'oppo', 'vivo', 'honor')) NOT VALID;
ALTER TABLE devices VALIDATE CONSTRAINT devices_provider_check;
ALTER TABLE deliveries DROP CONSTRAINT deliveries_provider_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_provider_check
    CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms', 'xiaomi', 'oppo', 'vivo', 'honor')) NOT VALID;
ALTER TABLE provider_credentials DROP CONSTRAINT provider_credentials_provider_check;
ALTER TABLE provider_credentials ADD CONSTRAINT provider_credentials_provider_check
    CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms', 'xiaomi', 'oppo', 'vivo', 'honor'));

-- replaced: this identity could not deliver, and another identity of the same phone was
-- tried instead; it is not a failure of the notification.
ALTER TABLE deliveries DROP CONSTRAINT deliveries_status_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_status_check
    CHECK (status IN ('sent', 'invalid', 'failed', 'replaced')) NOT VALID;

-- +goose Down
ALTER TABLE provider_credentials DROP CONSTRAINT provider_credentials_provider_check;
ALTER TABLE provider_credentials ADD CONSTRAINT provider_credentials_provider_check CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms'));
ALTER TABLE deliveries DROP CONSTRAINT deliveries_status_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_status_check CHECK (status IN ('sent', 'invalid', 'failed'));
ALTER TABLE deliveries DROP CONSTRAINT deliveries_provider_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_provider_check CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms'));
ALTER TABLE devices DROP CONSTRAINT devices_provider_check;
ALTER TABLE devices ADD CONSTRAINT devices_provider_check CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms'));
ALTER TABLE devices DROP COLUMN installation_id;
