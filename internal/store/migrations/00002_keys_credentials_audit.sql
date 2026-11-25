-- +goose Up

-- A service is one backend that calls Rezify (for example payment-service).
CREATE TABLE services (
    id         uuid PRIMARY KEY,
    name       text NOT NULL UNIQUE CHECK (length(name) BETWEEN 1 AND 100),
    created_at timestamptz NOT NULL DEFAULT now()
);

-- Only the SHA-256 of a key is stored; the key itself is shown once at creation.
CREATE TABLE api_keys (
    id             uuid PRIMARY KEY,
    service_id     uuid NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    key_hash       bytea NOT NULL UNIQUE CHECK (length(key_hash) = 32),
    display_prefix text NOT NULL CHECK (length(display_prefix) BETWEEN 8 AND 20),
    live           boolean NOT NULL,
    env_ids        uuid[] NOT NULL CHECK (cardinality(env_ids) BETWEEN 1 AND 100),
    scopes         text[] NOT NULL CHECK (cardinality(scopes) BETWEEN 1 AND 50),
    lane           text NOT NULL DEFAULT 'any' CHECK (lane IN ('any', 'transactional', 'bulk')),
    expires_at     timestamptz,
    revoked_at     timestamptz,
    last_used_at   timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now()
);

-- Provider secrets (FCM service account, APNs .p8, VAPID, ...), sealed by internal/secrets.
CREATE TABLE provider_credentials (
    id          uuid PRIMARY KEY,
    env_id      uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    provider    text NOT NULL CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms')),
    sealed      bytea NOT NULL,
    key_version integer NOT NULL CHECK (key_version > 0),
    fingerprint text NOT NULL CHECK (length(fingerprint) BETWEEN 1 AND 200),
    status      text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'failing', 'disabled')),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (env_id, provider)
);

CREATE INDEX provider_credentials_by_key_version ON provider_credentials (env_id, key_version, id);

ALTER TABLE provider_credentials ENABLE ROW LEVEL SECURITY;
ALTER TABLE provider_credentials FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON provider_credentials
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

-- Install-wide history of security-relevant changes. Never holds secrets.
CREATE TABLE audit_log (
    id         uuid PRIMARY KEY,
    at         timestamptz NOT NULL DEFAULT now(),
    actor_type text NOT NULL CHECK (actor_type IN ('member', 'service', 'system')),
    actor_id   text NOT NULL CHECK (length(actor_id) BETWEEN 1 AND 100),
    action     text NOT NULL CHECK (length(action) BETWEEN 1 AND 100),
    target     text NOT NULL CHECK (length(target) BETWEEN 1 AND 200),
    env_id     uuid,
    ip         inet,
    meta       jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(meta) = 'object')
);

CREATE INDEX audit_log_by_time ON audit_log (at DESC, id);

-- Append-only, enforced in the database so it also binds the table owner.
-- +goose StatementBegin
CREATE FUNCTION audit_log_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_log is append-only';
END
$$;
-- +goose StatementEnd

CREATE TRIGGER audit_log_no_update_delete BEFORE UPDATE OR DELETE ON audit_log
    FOR EACH ROW EXECUTE FUNCTION audit_log_append_only();
CREATE TRIGGER audit_log_no_truncate BEFORE TRUNCATE ON audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION audit_log_append_only();

-- +goose Down
DROP TABLE audit_log;
DROP FUNCTION audit_log_append_only();
DROP TABLE provider_credentials;
DROP TABLE api_keys;
DROP TABLE services;
