-- +goose Up

-- Dashboard users (spec 3, 9.5). Install-wide: one install is one company, and a
-- member's access is given per app through member_roles. Passwords are Argon2id PHC
-- strings; the TOTP secret is sealed by internal/secrets with the member's id as AAD.
CREATE TABLE members (
    id               uuid PRIMARY KEY,
    email            text NOT NULL UNIQUE CHECK (length(email) BETWEEN 3 AND 254 AND email = lower(email)),
    password_hash    text NOT NULL CHECK (length(password_hash) BETWEEN 20 AND 300),
    owner            boolean NOT NULL DEFAULT false,
    status           text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    totp_sealed      bytea,
    totp_key_version integer CHECK (totp_key_version > 0),
    -- Set once the member has proved the secret with a code; until then it is pending.
    totp_enabled_at  timestamptz,
    -- The last TOTP step accepted, so a code works once.
    totp_last_step   bigint NOT NULL DEFAULT 0,
    created_at       timestamptz NOT NULL DEFAULT now(),
    last_login_at    timestamptz,
    CHECK ((totp_sealed IS NULL) = (totp_key_version IS NULL)),
    CHECK (totp_enabled_at IS NULL OR totp_sealed IS NOT NULL)
);

CREATE INDEX members_by_totp_key_version ON members (totp_key_version, id) WHERE totp_sealed IS NOT NULL;

CREATE TABLE member_roles (
    member_id uuid NOT NULL REFERENCES members (id) ON DELETE CASCADE,
    app_id    uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
    role      text NOT NULL CHECK (role IN ('admin', 'editor', 'viewer')),
    PRIMARY KEY (member_id, app_id)
);

CREATE INDEX member_roles_by_app ON member_roles (app_id, member_id);

-- Only hashes of the session and CSRF tokens are stored.
CREATE TABLE member_sessions (
    id           uuid PRIMARY KEY,
    member_id    uuid NOT NULL REFERENCES members (id) ON DELETE CASCADE,
    token_hash   bytea NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    csrf_hash    bytea NOT NULL CHECK (length(csrf_hash) = 32),
    ip           inet,
    user_agent   text CHECK (length(user_agent) <= 300),
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    revoked_at   timestamptz
);

CREATE INDEX member_sessions_by_member ON member_sessions (member_id, created_at DESC);
CREATE INDEX member_sessions_expiry ON member_sessions (expires_at);

-- Install-wide switches the owner sets. One row.
CREATE TABLE install_settings (
    id           boolean PRIMARY KEY DEFAULT true CHECK (id),
    require_totp boolean NOT NULL DEFAULT false
);
INSERT INTO install_settings DEFAULT VALUES;

GRANT SELECT, INSERT, UPDATE ON members TO rezify_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON member_roles TO rezify_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON member_sessions TO rezify_runtime;
GRANT SELECT, UPDATE ON install_settings TO rezify_runtime;

-- +goose Down
DROP TABLE install_settings;
DROP TABLE member_sessions;
DROP TABLE member_roles;
DROP TABLE members;
