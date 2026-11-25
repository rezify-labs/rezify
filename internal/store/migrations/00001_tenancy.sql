-- +goose Up

-- An app is one product (for example a mobile app); each has a development and a
-- production environment with separate credentials, subscribers and devices.
CREATE TABLE apps (
    id         uuid PRIMARY KEY,
    name       text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE environments (
    id             uuid PRIMARY KEY,
    app_id         uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
    kind           text NOT NULL CHECK (kind IN ('development', 'production')),
    public_key     text NOT NULL UNIQUE CHECK (length(public_key) BETWEEN 16 AND 100),
    default_locale text NOT NULL DEFAULT 'en' CHECK (length(default_locale) BETWEEN 2 AND 35),
    created_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (app_id, kind)
);

CREATE TABLE subscribers (
    id          uuid PRIMARY KEY,
    env_id      uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    external_id text NOT NULL CHECK (length(external_id) BETWEEN 1 AND 255),
    locale      text CHECK (length(locale) BETWEEN 2 AND 35),
    timezone    text CHECK (length(timezone) BETWEEN 1 AND 64),
    attributes  jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(attributes) = 'object'),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (env_id, external_id)
);

CREATE INDEX subscribers_attributes ON subscribers USING gin (attributes jsonb_path_ops);

CREATE TABLE devices (
    id            uuid PRIMARY KEY,
    env_id        uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    subscriber_id uuid REFERENCES subscribers (id) ON DELETE CASCADE,
    platform      text NOT NULL CHECK (platform IN ('android', 'ios', 'web')),
    provider      text NOT NULL CHECK (provider IN ('fcm', 'apns', 'webpush', 'hms')),
    token         text NOT NULL CHECK (length(token) BETWEEN 1 AND 4096),
    app_version   text CHECK (length(app_version) <= 64),
    manufacturer  text CHECK (length(manufacturer) <= 64),
    active        boolean NOT NULL DEFAULT true,
    last_seen_at  timestamptz NOT NULL DEFAULT now(),
    created_at    timestamptz NOT NULL DEFAULT now(),
    UNIQUE (env_id, provider, token)
);

CREATE INDEX devices_by_subscriber ON devices (env_id, subscriber_id) WHERE active;

-- Row-level security is the second wall between environments (the first is the store
-- API, which always scopes by env_id). A row is visible only inside a transaction that
-- set rezify.env_id to its environment. FORCE applies the policy to the table owner too;
-- the store refuses to run as a superuser or a BYPASSRLS role, which would skip it.
ALTER TABLE subscribers ENABLE ROW LEVEL SECURITY;
ALTER TABLE subscribers FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON subscribers
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

ALTER TABLE devices ENABLE ROW LEVEL SECURITY;
ALTER TABLE devices FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON devices
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

-- +goose Down
DROP TABLE devices;
DROP TABLE subscribers;
DROP TABLE environments;
DROP TABLE apps;
