#!/usr/bin/env bash
# Local development: PostgreSQL in Docker, Rezify with every role in one process and the
# memory queue, and a dev owner to sign in to the dashboard with. Not for production.
#   dev/up.sh        start (or restart) everything; prints the sign-in details
#   dev/down.sh      stop Rezify and remove the database container
set -euo pipefail
umask 077 # dev/.state holds the master key and the owner password
cd "$(dirname "$0")/.."
DIR=dev/.state
mkdir -p "$DIR"
PG=rezify-dev-pg
PORT=55432

if ! docker ps --format '{{.Names}}' | grep -qx "$PG"; then
  docker rm -f "$PG" >/dev/null 2>&1 || true
  docker run -d --name "$PG" -p 127.0.0.1:$PORT:5432 -e POSTGRES_PASSWORD=dev postgres:17-alpine >/dev/null
  until docker exec "$PG" pg_isready -U postgres >/dev/null 2>&1; do sleep 1; done
  sleep 1
  docker exec -i "$PG" psql -q -U postgres <<'SQL'
CREATE ROLE rezify_owner   LOGIN PASSWORD 'owner' NOSUPERUSER NOBYPASSRLS;
CREATE ROLE rezify_runtime NOLOGIN NOSUPERUSER NOBYPASSRLS;
CREATE ROLE rezify         LOGIN PASSWORD 'rezify' NOSUPERUSER NOBYPASSRLS IN ROLE rezify_runtime;
CREATE DATABASE rezify OWNER rezify_owner;
SQL
fi

[ -f "$DIR/master_key" ] || go run ./cmd/rezify keys generate > "$DIR/master_key"
export REZIFY_MIGRATION_DATABASE_URL="postgres://rezify_owner:owner@127.0.0.1:$PORT/rezify?sslmode=disable"
export REZIFY_DATABASE_URL="postgres://rezify:rezify@127.0.0.1:$PORT/rezify?sslmode=disable"
export REZIFY_MASTER_KEYS="1:$(tail -n1 "$DIR/master_key")"
export REZIFY_QUEUE_DRIVER=memory REZIFY_HTTP_ADDR=127.0.0.1:8080 REZIFY_WEBHOOK_ALLOW_PRIVATE=true REZIFY_LOG_LEVEL=info

go build -o bin/rezify ./cmd/rezify
bin/rezify migrate >/dev/null

if [ ! -f "$DIR/owner_password" ]; then
  openssl rand -base64 18 > "$DIR/owner_password"
  bin/rezify admin create-owner dev@rezify.local < "$DIR/owner_password" >/dev/null
  bin/rezify admin create-app "Demo app" > "$DIR/app.txt"
fi

[ -f "$DIR/rezify.pid" ] && kill "$(cat "$DIR/rezify.pid")" 2>/dev/null || true
nohup bin/rezify serve --roles all > "$DIR/rezify.log" 2>&1 &
echo $! > "$DIR/rezify.pid"
until curl -sf http://127.0.0.1:8080/healthz >/dev/null; do sleep 0.5; done
echo "Rezify: http://127.0.0.1:8080 (log: $DIR/rezify.log)"
echo "Sign in: dev@rezify.local / $(cat "$DIR/owner_password")"
