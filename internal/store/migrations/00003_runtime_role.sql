-- +goose Up

-- Rezify runs as a role that owns nothing. Migrations run as the owner; the runtime role
-- (any login role that is a member of rezify_runtime) gets only the rights below. A
-- table owner can disable triggers and row-level security, so if the runtime role owned
-- the tables, one SQL injection could erase the audit trail or read other tenants' data.
-- See docs/operations/database-roles.md.
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'rezify_runtime') THEN
        RAISE EXCEPTION 'role rezify_runtime does not exist; create it before migrating (docs/operations/database-roles.md)';
    END IF;
END
$$;
-- +goose StatementEnd

GRANT USAGE ON SCHEMA public TO rezify_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE
    ON apps, environments, subscribers, devices, services, api_keys, provider_credentials
    TO rezify_runtime;
-- The audit log can be read and appended to, never changed.
GRANT SELECT, INSERT ON audit_log TO rezify_runtime;

-- +goose Down
REVOKE ALL ON apps, environments, subscribers, devices, services, api_keys, provider_credentials, audit_log
    FROM rezify_runtime;
REVOKE USAGE ON SCHEMA public FROM rezify_runtime;
