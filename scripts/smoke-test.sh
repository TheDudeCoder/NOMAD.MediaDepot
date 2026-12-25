#!/usr/bin/env bash
# Tests a built image the way NOMAD runs it: one container, two mounts, no extra
# flags the custom-app form cannot set. Usage: scripts/smoke-test.sh IMAGE
set -euo pipefail
docker() { MSYS_NO_PATHCONV=1 command docker "$@"; } # for Git Bash on Windows

image=${1:?usage: smoke-test.sh IMAGE}
name=media-depot-smoke-$$
port=${PORT:-18080}
base=http://127.0.0.1:$port
work=$(mktemp -d)

cleanup() {
  docker rm -f "$name" >/dev/null 2>&1 || true
  docker volume rm "$name-config" "$name-media" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT
fail() { echo "FAILED: $*" >&2; docker logs "$name" 2>&1 | tail -20 >&2; exit 1; }
helper() { docker run --rm -v "$name-config:/config" -v "$name-media:/media" busybox:1.37 sh -c "$1"; }
status() { curl -s -o /dev/null -w '%{http_code}' -b "$work/jar" -c "$work/jar" "$@"; }
start() {
  docker run -d --name "$name" --memory 256m --cpus 1 -p "127.0.0.1:$port:8080" -v "$name-config:/config" -v "$name-media:/media" \
    -e MEDIA_DEPOT_DESTINATION_ID=smoke -e MEDIA_DEPOT_SETUP_SECRET=smoke-test-secret "$@" "$image" >/dev/null
  for _ in $(seq 100); do
    [ "$(status "$base/health/live" || true)" = 200 ] && return
    sleep 0.1
  done
  fail "did not start"
}

docker volume create "$name-config" >/dev/null
docker volume create "$name-media" >/dev/null
helper 'chown 1000:1000 /config /media'

start
[ "$(docker inspect -f '{{.Config.User}}' "$name")" = 1000:1000 ] || fail "runs as root"
[ "$(status "$base/health/ready")" = 503 ] || fail "ready without a marker file"
helper '[ -z "$(ls -A /media)" ]' || fail "wrote to an unrecognized drive"
echo "ok: starts as non-root, and leaves an unrecognized drive alone"

helper 'echo smoke > /media/.media-depot-destination'
[ "$(status "$base/health/ready")" = 200 ] || fail "not ready with a marker file"
[ "$(status "$base/")" = 303 ] || fail "the start page is not protected"
[ "$(status "$base/setup" -d 'secret=wrong&username=a&password=0123456789&confirm=0123456789')" = 422 ] || fail "accepted a wrong setup secret"
[ "$(status "$base/setup" -d 'secret=smoke-test-secret&username=admin&password=0123456789&confirm=0123456789')" = 303 ] || fail "setup"
[ "$(status "$base/downloads")" = 200 ] || fail "downloads page"
echo "ok: setup and sign-in"

docker rm -f "$name" >/dev/null
start --read-only --cap-drop ALL --security-opt no-new-privileges
[ "$(status "$base/settings")" = 200 ] || fail "the session or database did not survive recreation"
for _ in $(seq 60); do
  health=$(docker inspect -f '{{.State.Health.Status}}' "$name")
  [ "$health" = healthy ] && break
  sleep 0.5
done
[ "$health" = healthy ] || fail "health check says $health"
echo "ok: data survives recreation, works read-only without capabilities, healthy"

docker exec "$name" /media-depot backup /config/backups/smoke.db || fail "backup"
helper 'test -s /config/backups/smoke.db' || fail "backup is empty"
docker stop -t 10 "$name" >/dev/null
[ "$(docker inspect -f '{{.State.ExitCode}}' "$name")" = 0 ] || fail "did not shut down cleanly"
echo "ok: backup and clean shutdown"
