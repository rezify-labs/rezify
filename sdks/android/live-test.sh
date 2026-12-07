#!/usr/bin/env bash
# Runs the SDK's LiveServerTest against the local dev stack (dev/up.sh), development
# environment. Creates an identity-verification secret for it if needed.
set -euo pipefail
cd "$(dirname "$0")"
ROOT=../..
STATE=$ROOT/dev/.state
[ -f "$STATE/app.txt" ] || { echo "start the dev stack first: dev/up.sh"; exit 1; }
DEV_ENV=$(awk '/development environment/ {print $3}' "$STATE/app.txt")
KEY=$(awk '/development environment/ {print $6}' "$STATE/app.txt")
umask 077
admin() {
  REZIFY_QUEUE_DRIVER=memory \
  REZIFY_DATABASE_URL="postgres://rezify:rezify@127.0.0.1:55432/rezify?sslmode=disable" \
  REZIFY_MIGRATION_DATABASE_URL="postgres://rezify_owner:owner@127.0.0.1:55432/rezify?sslmode=disable" \
  REZIFY_MASTER_KEYS="1:$(tail -n1 "$STATE/master_key")" \
  "$ROOT/bin/rezify" admin "$@"
}
if [ ! -f "$STATE/idv_dev" ]; then
  admin idv-secret "$DEV_ENV" | grep -oE 'rzf_idv_[A-Za-z0-9_-]+' > "$STATE/idv_dev.tmp"
  [ -s "$STATE/idv_dev.tmp" ] || { rm -f "$STATE/idv_dev.tmp"; echo "could not create the secret"; exit 1; }
  mv "$STATE/idv_dev.tmp" "$STATE/idv_dev"
fi
if [ ! -f "$STATE/live_key" ]; then
  SERVICE=$(admin create-service "SDK live test" | grep -Eo '[0-9a-f]{8}-[0-9a-f-]{27}' | head -n1)
  admin create-key "$SERVICE" "$DEV_ENV" notifications:send | grep -Eo 'rzf_test_[A-Za-z0-9_-]+' | head -n1 > "$STATE/live_key.tmp"
  [ -s "$STATE/live_key.tmp" ] || { rm -f "$STATE/live_key.tmp"; echo "could not create the service key"; exit 1; }
  mv "$STATE/live_key.tmp" "$STATE/live_key"
fi
export REZIFY_LIVE_ENV="$DEV_ENV"
REZIFY_LIVE_SERVICE_KEY="$(cat "$STATE/live_key")"
export REZIFY_LIVE_SERVICE_KEY
REZIFY_LIVE_URL=http://127.0.0.1:8080 REZIFY_LIVE_APP_KEY="$KEY" REZIFY_LIVE_IDV_SECRET="$(cat "$STATE/idv_dev")" \
  ./gradlew --no-daemon -q :rezify:testDebugUnitTest --tests '*LiveServerTest*' --rerun-tasks
echo "live test passed against http://127.0.0.1:8080"
