-- +goose Up

-- Certificates and the ACME account key obtained in REZIFY_TLS_MODE=acme, sealed with the
-- master keys. Kept in the database so every instance shares one certificate instead of
-- each asking the CA (and hitting its rate limits).
CREATE TABLE tls_cache (
    name        text PRIMARY KEY CHECK (length(name) BETWEEN 1 AND 255),
    sealed      bytea NOT NULL,
    key_version integer NOT NULL CHECK (key_version > 0),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

GRANT SELECT, INSERT, UPDATE, DELETE ON tls_cache TO rezify_runtime;

-- +goose Down
DROP TABLE tls_cache;
