#!/usr/bin/env bash
# Runs LiveServerTests (Swift in Docker, on Linux) against the local dev stack (dev/up.sh),
# development environment. Creates an identity-verification secret for it if needed.
set -euo pipefail
cd "$(dirname "$0")"
ROOT=../..
STATE=$ROOT/dev/.state
[ -f "$STATE/app.txt" ] || { echo "start the dev stack first: dev/up.sh"; exit 1; }
DEV_ENV=$(awk '/development environment/ {print $3}' "$STATE/app.txt")
KEY=$(awk '/development environment/ {print $6}' "$STATE/app.txt")
umask 077
if [ ! -f "$STATE/idv_dev" ]; then
  REZIFY_QUEUE_DRIVER=memory \
  REZIFY_DATABASE_URL="postgres://rezify:rezify@127.0.0.1:55432/rezify?sslmode=disable" \
  REZIFY_MIGRATION_DATABASE_URL="postgres://rezify_owner:owner@127.0.0.1:55432/rezify?sslmode=disable" \
  REZIFY_MASTER_KEYS="1:$(tail -n1 "$STATE/master_key")" \
  "$ROOT/bin/rezify" admin idv-secret "$DEV_ENV" | grep -oE 'rzf_idv_[A-Za-z0-9_-]+' > "$STATE/idv_dev.tmp"
  [ -s "$STATE/idv_dev.tmp" ] || { rm -f "$STATE/idv_dev.tmp"; echo "could not create the secret"; exit 1; }
  mv "$STATE/idv_dev.tmp" "$STATE/idv_dev"
fi
export REZIFY_LIVE_USER="sdk-live-ios-$(date +%s)"
export REZIFY_LIVE_URL=http://127.0.0.1:8080 REZIFY_LIVE_APP_KEY="$KEY"
REZIFY_LIVE_HASH=$(python3 -c 'import hashlib,hmac,os,sys
print(hmac.new(open(sys.argv[1]).read().strip().encode(), os.environ["REZIFY_LIVE_USER"].encode(), hashlib.sha256).hexdigest())' "$STATE/idv_dev")
export REZIFY_LIVE_HASH
[ -s "$STATE/live_key" ] || { echo "run sdks/android/live-test.sh once (it creates the service key)"; exit 1; }
export REZIFY_LIVE_ENV="$DEV_ENV"
REZIFY_LIVE_SERVICE_KEY=$(cat "$STATE/live_key")
export REZIFY_LIVE_SERVICE_KEY
out=$(docker run --rm --network host -u "$(id -u):$(id -g)" -e HOME=/tmp -e REZIFY_LIVE_URL -e REZIFY_LIVE_APP_KEY -e REZIFY_LIVE_USER -e REZIFY_LIVE_ENV -e REZIFY_LIVE_SERVICE_KEY \
  -e REZIFY_LIVE_HASH -v "$PWD/..":/src -w /src/ios swift:6.0-jammy swift test --filter LiveServerTests 2>&1) || { echo "$out"; exit 1; }
grep -q "testTheServerAcceptsWhatTheSdkSends' passed" <<<"$out" || { echo "$out"; echo "the live test did not run"; exit 1; }
echo "live test passed against $REZIFY_LIVE_URL"
