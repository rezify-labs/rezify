-- +goose Up

-- Delivery outcomes counted in 5-minute buckets, for the dashboard's overview. Written in
-- the same statement as the deliveries (InsertDeliveries), so reading them never scans
-- the deliveries partitions. Each statement adds to one of 8 shards, chosen by the
-- clock, so concurrent workers of one environment rarely wait on the same row. Kept 90
-- days (scheduler maintenance).
CREATE TABLE delivery_stats (
    env_id      uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    bucket      timestamptz NOT NULL,
    provider    text NOT NULL CHECK (length(provider) BETWEEN 1 AND 32),
    status      text NOT NULL CHECK (status IN ('sent', 'invalid', 'failed', 'replaced', 'skipped')),
    error_class text NOT NULL DEFAULT '' CHECK (length(error_class) <= 32),
    shard       smallint NOT NULL CHECK (shard BETWEEN 0 AND 7),
    n           bigint NOT NULL CHECK (n >= 0),
    PRIMARY KEY (env_id, bucket, provider, status, error_class, shard)
);

ALTER TABLE delivery_stats ENABLE ROW LEVEL SECURITY;
ALTER TABLE delivery_stats FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON delivery_stats
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

GRANT SELECT, INSERT, UPDATE, DELETE ON delivery_stats TO rezify_runtime;

-- +goose Down
DROP TABLE delivery_stats;
