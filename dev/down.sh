#!/usr/bin/env bash
# Stops the local Rezify and removes its database container (and its data).
cd "$(dirname "$0")/.."
[ -f dev/.state/rezify.pid ] && kill "$(cat dev/.state/rezify.pid)" 2>/dev/null
docker rm -f rezify-dev-pg >/dev/null 2>&1
rm -rf dev/.state
echo "stopped"
