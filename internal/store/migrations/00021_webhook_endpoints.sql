-- +goose Up

-- Event webhook endpoints (spec 4.1): an environment's HTTPS receivers and the events
-- each wants. At most 20 per environment (enforced by the API under a lock). disabled
-- is set by the delivery worker after 3 days of failures (2.2b), or by the owner.
CREATE TABLE webhook_endpoints (
    id              uuid PRIMARY KEY,
    env_id          uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    url             text NOT NULL CHECK (length(url) BETWEEN 8 AND 2048),
    events          text[] NOT NULL CHECK (cardinality(events) BETWEEN 1 AND 4
                        AND events <@ ARRAY['notification.accepted', 'delivery.sent', 'delivery.failed', 'device.invalidated']),
    description     text NOT NULL DEFAULT '' CHECK (length(description) <= 200),
    enabled         boolean NOT NULL DEFAULT true,
    disabled_reason text CHECK (disabled_reason IN ('owner', 'failing')),
    failing_since   timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    CHECK (enabled = (disabled_reason IS NULL)),
    UNIQUE (env_id, id)
);

-- UNIQUE (env_id, id) also serves listing an environment's endpoints.

-- Signing secrets, sealed with the master keys (AAD: environment and row). The newest
-- is current; a rotated one keeps signing until expires_at, so receivers can switch
-- without dropping events. At most two are valid at once.
CREATE TABLE webhook_secrets (
    id          uuid PRIMARY KEY,
    env_id      uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    endpoint_id uuid NOT NULL,
    sealed      bytea NOT NULL,
    key_version integer NOT NULL CHECK (key_version > 0),
    expires_at  timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now(),
    -- With env_id: foreign keys bypass RLS, so a secret can only ever belong to an
    -- endpoint of its own environment.
    FOREIGN KEY (env_id, endpoint_id) REFERENCES webhook_endpoints (env_id, id) ON DELETE CASCADE
);

CREATE INDEX webhook_secrets_endpoint ON webhook_secrets (env_id, endpoint_id, created_at DESC);

ALTER TABLE webhook_endpoints ENABLE ROW LEVEL SECURITY;
ALTER TABLE webhook_endpoints FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON webhook_endpoints
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

ALTER TABLE webhook_secrets ENABLE ROW LEVEL SECURITY;
ALTER TABLE webhook_secrets FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON webhook_secrets
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

GRANT SELECT, INSERT, UPDATE, DELETE ON webhook_endpoints, webhook_secrets TO rezify_runtime;

-- +goose Down
DROP TABLE webhook_secrets;
DROP TABLE webhook_endpoints;
