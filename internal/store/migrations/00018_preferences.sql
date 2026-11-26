-- +goose Up

-- A subscriber's opt-outs (spec 5.4 step 1): one row per category and channel they
-- changed. No row means enabled. Only push exists today; the channel column is there so
-- email and SMS (v2) need no schema change.
CREATE TABLE preferences (
    env_id        uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    subscriber_id uuid NOT NULL REFERENCES subscribers (id) ON DELETE CASCADE,
    category      text NOT NULL CHECK (category ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    channel       text NOT NULL CHECK (channel IN ('push')),
    enabled       boolean NOT NULL,
    updated_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (env_id, subscriber_id, category, channel)
);

-- The batch worker asks which of a batch's subscribers opted out of one category.
CREATE INDEX preferences_opted_out ON preferences (env_id, category, channel, subscriber_id) WHERE NOT enabled;

ALTER TABLE preferences ENABLE ROW LEVEL SECURITY;
ALTER TABLE preferences FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON preferences
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

GRANT SELECT, INSERT, UPDATE, DELETE ON preferences TO rezify_runtime;

-- skipped: not sent on purpose (the subscriber opted out of the category). As in 00011,
-- the widened checks are NOT VALID: existing rows satisfy the narrower ones, and goose
-- holds these locks until commit, so nothing here may scan deliveries.
ALTER TABLE deliveries DROP CONSTRAINT deliveries_status_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_status_check
    CHECK (status IN ('sent', 'invalid', 'failed', 'replaced', 'skipped')) NOT VALID;
ALTER TABLE deliveries DROP CONSTRAINT deliveries_error_class_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_error_class_check
    CHECK (error_class IN ('retry_exhausted', 'bad_request', 'credential', 'no_credential', 'no_provider', 'internal', 'no_identity', 'preference')) NOT VALID;

-- +goose Down
ALTER TABLE deliveries DROP CONSTRAINT deliveries_error_class_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_error_class_check
    CHECK (error_class IN ('retry_exhausted', 'bad_request', 'credential', 'no_credential', 'no_provider', 'internal', 'no_identity')) NOT VALID;
ALTER TABLE deliveries DROP CONSTRAINT deliveries_status_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_status_check CHECK (status IN ('sent', 'invalid', 'failed', 'replaced')) NOT VALID;
DROP TABLE preferences;
