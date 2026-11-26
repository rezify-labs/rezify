-- +goose Up

-- Templates (spec 6, 9.7): a message's title, body, image and data with {{tags}}. Every
-- save is a new version and versions are never changed, so a notification accepted with
-- version 3 can always be explained. content has the shape of a notification's inline
-- content; uses_subscriber records whether any field reads {{subscriber.…}}.
CREATE TABLE templates (
    id              uuid PRIMARY KEY,
    env_id          uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    key             text NOT NULL CHECK (key ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    version         integer NOT NULL CHECK (version > 0),
    content         jsonb NOT NULL CHECK (jsonb_typeof(content) = 'object' AND octet_length(content::text) <= 262144),
    uses_subscriber boolean NOT NULL,
    created_by      text NOT NULL CHECK (length(created_by) BETWEEN 1 AND 100),
    created_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (env_id, key, version)
);

-- A workflow (one push step for now) names its template by key; a notification takes
-- the template's latest version when it is accepted. category is what preferences,
-- frequency caps and quiet hours key on. A critical workflow ignores them all, so it
-- must be transactional.
CREATE TABLE workflows (
    id           uuid PRIMARY KEY,
    env_id       uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    key          text NOT NULL CHECK (key ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    category     text NOT NULL CHECK (category ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    lane         text NOT NULL CHECK (lane IN ('transactional', 'bulk')),
    critical     boolean NOT NULL DEFAULT false,
    template_key text NOT NULL CHECK (template_key ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (env_id, key),
    CHECK (NOT critical OR lane = 'transactional')
);

ALTER TABLE templates ENABLE ROW LEVEL SECURITY;
ALTER TABLE templates FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON templates
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

ALTER TABLE workflows ENABLE ROW LEVEL SECURITY;
ALTER TABLE workflows FORCE ROW LEVEL SECURITY;
CREATE POLICY env_isolation ON workflows
    USING (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid)
    WITH CHECK (env_id = NULLIF(current_setting('rezify.env_id', true), '')::uuid);

-- Versions are written once and never changed.
GRANT SELECT, INSERT ON templates TO rezify_runtime;
GRANT SELECT, INSERT, UPDATE ON workflows TO rezify_runtime;

-- +goose Down
DROP TABLE workflows;
DROP TABLE templates;
