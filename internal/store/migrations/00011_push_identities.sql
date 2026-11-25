-- +goose Up

-- One phone can hold several push identities: on a Xiaomi phone both an FCM token and
-- a MiPush token, on a Huawei phone with Google both FCM and HMS (spec 5.4 step 5). The
-- app sends the same installation_id with each, and the batch worker sends through one
-- identity, keeping the others as fallback.
--
-- Goose runs this file in one transaction, so every lock below is held until it
-- commits: nothing here may scan a table. The column is added without a default and its
-- check NOT VALID, and the widened provider and status checks are NOT VALID too and are
-- not validated: existing rows already satisfy the narrower checks they replace, and
-- new rows are checked.
ALTER TABLE devices ADD COLUMN installation_id text;
ALTER TABLE devices ADD CONSTRAINT devices_installation_id_check
    CHECK (length(installation_id) BETWEEN 1 AND 128) NOT VALID;

-- Chinese OEM push services join the providers. Their workers come later; until then a
-- phone registered with one of them is reached through its other identities.
ALTER TABLE devices DROP CONSTRAINT devices_provider_check;
ALTER TABLE devices ADD CONSTRAINT devices_provider_check
    CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms', 'xiaomi', 'oppo', 'vivo', 'honor')) NOT VALID;
ALTER TABLE deliveries DROP CONSTRAINT deliveries_provider_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_provider_check
    CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms', 'xiaomi', 'oppo', 'vivo', 'honor')) NOT VALID;
ALTER TABLE provider_credentials DROP CONSTRAINT provider_credentials_provider_check;
ALTER TABLE provider_credentials ADD CONSTRAINT provider_credentials_provider_check
    CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms', 'xiaomi', 'oppo', 'vivo', 'honor')) NOT VALID;

-- replaced: this identity could not deliver, and another identity of the same phone was
-- tried instead; it is not a failure of the notification. no_identity: a phone handed
-- on to an identity that was no longer usable, with none left.
ALTER TABLE deliveries DROP CONSTRAINT deliveries_status_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_status_check
    CHECK (status IN ('sent', 'invalid', 'failed', 'replaced')) NOT VALID;
ALTER TABLE deliveries DROP CONSTRAINT deliveries_error_class_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_error_class_check
    CHECK (error_class IN ('retry_exhausted', 'bad_request', 'credential', 'no_credential', 'no_provider', 'internal', 'no_identity')) NOT VALID;

-- +goose Down
-- NOT VALID, so rows written since the upgrade (vendor devices, replaced deliveries) do
-- not make the downgrade fail; such rows are left for the operator to remove.
ALTER TABLE deliveries DROP CONSTRAINT deliveries_error_class_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_error_class_check
    CHECK (error_class IN ('retry_exhausted', 'bad_request', 'credential', 'no_credential', 'no_provider', 'internal')) NOT VALID;
ALTER TABLE deliveries DROP CONSTRAINT deliveries_status_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_status_check CHECK (status IN ('sent', 'invalid', 'failed')) NOT VALID;
ALTER TABLE provider_credentials DROP CONSTRAINT provider_credentials_provider_check;
ALTER TABLE provider_credentials ADD CONSTRAINT provider_credentials_provider_check CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms')) NOT VALID;
ALTER TABLE deliveries DROP CONSTRAINT deliveries_provider_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_provider_check CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms')) NOT VALID;
ALTER TABLE devices DROP CONSTRAINT devices_provider_check;
ALTER TABLE devices ADD CONSTRAINT devices_provider_check CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms')) NOT VALID;
ALTER TABLE devices DROP COLUMN installation_id;
