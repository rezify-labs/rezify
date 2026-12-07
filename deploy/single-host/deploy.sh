#!/usr/bin/env bash
# Builds Rezify (dashboard under /app/) and the site, copies them to the host and
# (re)starts the stack. Secrets are made on the host on the first run and never leave it.
#   deploy/single-host/deploy.sh SSH_HOST
#   SKIP_SITE=1 deploy/single-host/deploy.sh SSH_HOST   keeps the site already on the host
set -euo pipefail
HOST=${1:?usage: deploy/single-host/deploy.sh SSH_HOST}
DIR=rezify-deploy
cd "$(dirname "$0")/../.."
OUT=$(mktemp -d)
# A failed build must not leave the /app/ dashboard where the next build embeds it.
BASE_BUILT=
cleanup() {
  rm -rf "$OUT"
  if [ -n "$BASE_BUILT" ]; then (cd dashboard && npm run build --silent); fi
}
trap cleanup EXIT

echo "build: dashboard (base /app/) and binary"
BASE_BUILT=1
(cd dashboard && npm ci --ignore-scripts --silent && REZIFY_DASHBOARD_BASE=/app/ npm run build --silent)
mkdir -p "$OUT/image/linux/amd64"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o "$OUT/image/linux/amd64/rezify" ./cmd/rezify
cp Dockerfile "$OUT/image/"
# Leave the embedded dashboard as a normal build would.
(cd dashboard && npm run build --silent)
BASE_BUILT=

echo "build: site"
if [ -n "${SKIP_SITE:-}" ]; then
  echo "  skipped"
elif [ -f site/package.json ]; then
  (cd site && npm ci --ignore-scripts --silent && npm run build --silent)
  cp -r site/dist "$OUT/site"
else
  mkdir -p "$OUT/site" && echo "Rezify" > "$OUT/site/index.html"
fi
cp deploy/single-host/{compose.yaml,init-db.sh,nginx.conf,proxy.inc,static.inc} "$OUT/"

echo "copy to $HOST:~/$DIR"
ssh "$HOST" "mkdir -p ~/$DIR && chmod 700 ~/$DIR"
rsync -a --delete --exclude .env --exclude owner.txt ${SKIP_SITE:+--exclude site} "$OUT/" "$HOST:$DIR/"
[ -n "${SKIP_SITE:-}" ] && ssh "$HOST" "mkdir -p ~/$DIR/site && [ -f ~/$DIR/site/index.html ] || echo Rezify > ~/$DIR/site/index.html"

ssh "$HOST" "DIR=$DIR REZIFY_OWNER_EMAIL=$(printf %q "${REZIFY_OWNER_EMAIL:-owner@rezify.local}") bash -s" <<'REMOTE'
set -euo pipefail
cd ~/"$DIR"
umask 077
docker build -q --build-arg TARGETPLATFORM=linux/amd64 -t rezify:local image >/dev/null
if [ ! -f .env ]; then
  key=$(docker run --rm rezify:local keys generate | tail -n1) # first: a failure leaves no half-written .env
  pw() { head -c 24 /dev/urandom | base64 | tr -d '/+=' ; }
  {
    echo "POSTGRES_PASSWORD=$(pw)"
    echo "REZIFY_OWNER_PASSWORD=$(pw)"
    echo "REZIFY_RUNTIME_PASSWORD=$(pw)"
    echo "REDIS_PASSWORD=$(pw)"
    echo "REZIFY_MASTER_KEYS=1:$key"
  } > .env
fi
docker compose up -d --remove-orphans --wait db redis
docker compose run --rm -T migrate </dev/null >/dev/null
docker compose up -d --remove-orphans rezify web
# Mounted config and site files change without changing the container: reload nginx.
docker compose restart web >/dev/null
if [ ! -f owner.txt ]; then
  email=${REZIFY_OWNER_EMAIL:-owner@rezify.local}
  password=$(head -c 24 /dev/urandom | base64 | tr -d '/+=')
  printf '%s' "$password" | docker compose exec -T rezify rezify admin create-owner "$email" >/dev/null
  printf 'Dashboard sign-in\nemail: %s\npassword: %s\n' "$email" "$password" > owner.txt
fi
for i in $(seq 30); do curl -sf http://127.0.0.1:8095/readyz >/dev/null && break; sleep 1; done
curl -sf http://127.0.0.1:8095/readyz >/dev/null || { echo "Rezify is not ready:"; docker compose logs --tail=50 rezify; exit 1; }
echo "up: http://127.0.0.1:8095 (site /, dashboard /app/, API /v1)"
echo "dashboard sign-in is in ~/$DIR/owner.txt on the host"
REMOTE
