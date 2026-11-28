#!/usr/bin/env bash
# Runs the web SDK against a throwaway Rezify on 127.0.0.1:18081, with its own database in
# the dev PostgreSQL container (dev/up.sh starts it): the Node contract test, then the
# Playwright tests in Chromium, then checks that the logged-out subscription ended
# anonymous and active.
#   sdks/web/scripts/server-it.sh      (after npm ci and npm run build in sdks/web)
set -euo pipefail
umask 077
ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
cd "$ROOT"
PG=rezify-dev-pg
DB=rezify_web_it
PORT=18081
STATE="$(mktemp -d)"
cleanup() {
  kill "$(cat "$STATE/pid" 2>/dev/null)" 2>/dev/null || true
  docker exec "$PG" psql -q -U postgres -c "DROP DATABASE IF EXISTS $DB WITH (FORCE)" >/dev/null 2>&1 || true
  rm -rf "$STATE"
}
trap cleanup EXIT

docker ps --format '{{.Names}}' | grep -qx "$PG" || { echo "start the dev PostgreSQL first: dev/up.sh"; exit 1; }
docker exec -e PGOPTIONS='-c client_min_messages=warning' "$PG" psql -q -U postgres \
  -c "DROP DATABASE IF EXISTS $DB WITH (FORCE)" -c "CREATE DATABASE $DB OWNER rezify_owner" >/dev/null

go build -o "$STATE/rezify" ./cmd/rezify
export REZIFY_MIGRATION_DATABASE_URL="postgres://rezify_owner:owner@127.0.0.1:55432/$DB?sslmode=disable"
export REZIFY_DATABASE_URL="postgres://rezify:rezify@127.0.0.1:55432/$DB?sslmode=disable"
export REZIFY_MASTER_KEYS="1:$("$STATE/rezify" keys generate | tail -n1)"
export REZIFY_QUEUE_DRIVER=memory REZIFY_HTTP_ADDR=127.0.0.1:$PORT REZIFY_LOG_LEVEL=warn
"$STATE/rezify" migrate >/dev/null
"$STATE/rezify" admin create-app "Web SDK IT" > "$STATE/app.txt"
PROD_ENV=$(awk '$1=="production"{print $3}' "$STATE/app.txt")
export REZIFY_IT_APP_KEY=$(awk '$1=="production"{print $6}' "$STATE/app.txt")
export REZIFY_IT_IDV_SECRET=$("$STATE/rezify" admin idv-secret "$PROD_ENV" | head -n1)
"$STATE/rezify" admin generate-vapid mailto:it@example.com "$STATE/vapid.json" > "$STATE/vapid.txt"
export REZIFY_IT_VAPID=$(grep -Eo '^B[A-Za-z0-9_-]{80,}$' "$STATE/vapid.txt" | head -n1)
export REZIFY_IT_URL="http://127.0.0.1:$PORT"
[ -n "$REZIFY_IT_VAPID" ] || { echo "no VAPID public key in generate-vapid output"; exit 1; }

"$STATE/rezify" serve --roles all > "$STATE/log" 2>&1 &
echo $! > "$STATE/pid"
for _ in $(seq 60); do curl -sf "$REZIFY_IT_URL/healthz" >/dev/null && break; sleep 0.5; done

cd sdks/web
npx vitest run test/server.test.ts 2>&1 | tee "$STATE/vitest.log" | grep -E "REZIFY_IT_ENDPOINT|✓|✗|×|FAIL|Tests" || true
grep -q "1 passed" "$STATE/vitest.log" || { echo "contract test failed"; cat "$STATE/vitest.log"; exit 1; }
ENDPOINT=$(grep -o 'REZIFY_IT_ENDPOINT=[^ ]*' "$STATE/vitest.log" | head -n1 | cut -d= -f2)
npx playwright test

ROW=$(docker exec "$PG" psql -qtA -U rezify_owner -d "$DB" -c \
  "SELECT set_config('rezify.env_id', '$PROD_ENV', false); SELECT (subscriber_id IS NULL)::text || ',' || active::text FROM devices WHERE provider = 'webpush' AND token LIKE '%' || '$ENDPOINT' || '%';" | tail -n1)
[ "$ROW" = "true,true" ] || { echo "after logout the subscription is (anonymous,active)=($ROW), want (true,true)"; exit 1; }
COUNT=$(docker exec "$PG" psql -qtA -U rezify_owner -d "$DB" -c \
  "SELECT set_config('rezify.env_id', '$PROD_ENV', false); SELECT count(*) FROM devices WHERE provider = 'webpush' AND subscriber_id IS NULL AND active;" | tail -n1)
[ "$COUNT" -ge 3 ] || { echo "want the contract and both browser subscriptions registered, found $COUNT"; exit 1; }
echo "web SDK OK against a real server: contract test, Playwright (CORS, service worker push), logout ends anonymous"
