-- +goose Up

-- Identity verification secrets (spec 9.4). The developer's backend signs a subscriber's
-- external id with the environment's secret; client SDK calls carry the signature. Rows
-- are sealed with the master keys. While a secret is rotated, the previous one keeps
-- working until expires_at, so backends can be redeployed without breaking logins.
CREATE TABLE idv_secrets (
    id          uuid PRIMARY KEY,
    env_id      uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    sealed      bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 1 AND 1024),
    key_version integer NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz -- NULL for the current secret
);

CREATE UNIQUE INDEX idv_secrets_one_current ON idv_secrets (env_id) WHERE expires_at IS NULL;
CREATE INDEX idv_secrets_by_env ON idv_secrets (env_id, created_at);

ALTER TABLE idv_secrets ENABLE ROW LEVEL SECURITY;
ALTER TABLE idv_secrets FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON idv_secrets
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

GRANT SELECT, INSERT, UPDATE, DELETE ON idv_secrets TO rezify_runtime;

-- Production environments always require identity verification; development ones may
-- relax it while a developer integrates.
ALTER TABLE environments
    ADD COLUMN idv_required boolean NOT NULL DEFAULT true,
    ADD CONSTRAINT environments_idv_required_in_production CHECK (idv_required OR kind = 'development');

-- +goose Down
ALTER TABLE environments
    DROP CONSTRAINT environments_idv_required_in_production,
    DROP COLUMN idv_required;
REVOKE ALL ON idv_secrets FROM rezify_runtime;
DROP TABLE idv_secrets;
