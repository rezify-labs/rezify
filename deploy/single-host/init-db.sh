#!/bin/sh
# First start of the database only: the two roles of docs/operations/database-roles.md.
set -eu
psql -v ON_ERROR_STOP=1 -U postgres \
  -v owner_pw="$REZIFY_OWNER_PASSWORD" -v runtime_pw="$REZIFY_RUNTIME_PASSWORD" <<'SQL'
CREATE ROLE rezify_owner   LOGIN PASSWORD :'owner_pw' NOSUPERUSER NOBYPASSRLS;
CREATE ROLE rezify_runtime NOLOGIN NOSUPERUSER NOBYPASSRLS;
CREATE ROLE rezify         LOGIN PASSWORD :'runtime_pw' NOSUPERUSER NOBYPASSRLS IN ROLE rezify_runtime;
CREATE DATABASE rezify OWNER rezify_owner;
\connect rezify
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
SQL
