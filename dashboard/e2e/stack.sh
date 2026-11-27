#!/usr/bin/env bash
# The end-to-end stack: a throwaway PostgreSQL in Docker, Rezify with every role and the
# memory queue on 127.0.0.1:8090, and an owner. Playwright starts it and stops it.
# Needs the dashboard built first (npm run build), so the binary embeds it.
set -euo pipefail
umask 077
cd "$(dirname "$0")/../.."
STATE=dashboard/e2e/.state
rm -rf "$STATE" && mkdir -p "$STATE"
PG=rezify-e2e-pg
PORT=${E2E_PG_PORT:-55433}

docker rm -f "$PG" >/dev/null 2>&1 || true
docker run -d --name "$PG" -p 127.0.0.1:"$PORT":5432 -e POSTGRES_PASSWORD=e2e postgres:17-alpine >/dev/null
trap 'docker rm -f "$PG" >/dev/null 2>&1 || true' EXIT INT TERM
until docker exec "$PG" pg_isready -U postgres >/dev/null 2>&1; do sleep 0.5; done
sleep 1
docker exec -i "$PG" psql -q -U postgres <<'SQL'
CREATE ROLE rezify_owner   LOGIN PASSWORD 'owner' NOSUPERUSER NOBYPASSRLS;
CREATE ROLE rezify_runtime NOLOGIN NOSUPERUSER NOBYPASSRLS;
CREATE ROLE rezify         LOGIN PASSWORD 'rezify' NOSUPERUSER NOBYPASSRLS IN ROLE rezify_runtime;
CREATE DATABASE rezify OWNER rezify_owner;
SQL

go build -o "$STATE/rezify" ./cmd/rezify
export REZIFY_MIGRATION_DATABASE_URL="postgres://rezify_owner:owner@127.0.0.1:$PORT/rezify?sslmode=disable"
export REZIFY_DATABASE_URL="postgres://rezify:rezify@127.0.0.1:$PORT/rezify?sslmode=disable"
export REZIFY_MASTER_KEYS="1:$("$STATE/rezify" keys generate | tail -n1)"
# Every test signs in again, so the sign-in limits are raised for this stack only.
export REZIFY_RATE_LIMIT_DASHBOARD_LOGIN_FAILURES=100,1000 REZIFY_RATE_LIMIT_DASHBOARD_MEMBER_FAILURES=100,1000
export REZIFY_QUEUE_DRIVER=memory REZIFY_HTTP_ADDR=127.0.0.1:8090 REZIFY_WEBHOOK_ALLOW_PRIVATE=true REZIFY_LOG_LEVEL=warn
"$STATE/rezify" migrate >/dev/null
openssl rand -hex 16 > "$STATE/owner_password"
"$STATE/rezify" admin create-owner owner@e2e.test < "$STATE/owner_password" >/dev/null
"$STATE/rezify" admin create-app "E2E app" > "$STATE/app.txt"
# Not exec: the trap removes the database when Playwright stops the server.
"$STATE/rezify" serve --roles all
