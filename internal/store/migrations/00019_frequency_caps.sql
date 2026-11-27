-- +goose Up

-- A workflow's frequency cap (spec 5.4 step 3): at most cap_count sends of its category
-- to one subscriber in any cap_window_seconds. Both or neither; never on a critical
-- workflow, which ignores caps. The counters live in Redis (internal/freqcap).
ALTER TABLE workflows
    ADD COLUMN cap_count integer CHECK (cap_count BETWEEN 1 AND 100),
    ADD COLUMN cap_window_seconds integer CHECK (cap_window_seconds BETWEEN 60 AND 604800),
    ADD CONSTRAINT workflows_cap_check CHECK ((cap_count IS NULL) = (cap_window_seconds IS NULL) AND (cap_count IS NULL OR NOT critical));

-- frequency_cap: skipped because the subscriber reached the cap. NOT VALID as in 00018.
ALTER TABLE deliveries DROP CONSTRAINT deliveries_error_class_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_error_class_check
    CHECK (error_class IN ('retry_exhausted', 'bad_request', 'credential', 'no_credential', 'no_provider', 'internal', 'no_identity', 'preference', 'frequency_cap')) NOT VALID;

-- +goose Down
ALTER TABLE deliveries DROP CONSTRAINT deliveries_error_class_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_error_class_check
    CHECK (error_class IN ('retry_exhausted', 'bad_request', 'credential', 'no_credential', 'no_provider', 'internal', 'no_identity', 'preference')) NOT VALID;
ALTER TABLE workflows DROP CONSTRAINT workflows_cap_check, DROP COLUMN cap_window_seconds, DROP COLUMN cap_count;
