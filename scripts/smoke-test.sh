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
    "$@" "$image" >/dev/null
  for _ in $(seq 100); do
    [ "$(status "$base/health/live" || true)" = 200 ] && return
    sleep 0.1
  done
  fail "did not start"
}

docker volume create "$name-config" >/dev/null
docker volume create "$name-media" >/dev/null

start
unprivileged() {
  docker run --rm --pid "container:$name" busybox:1.37 grep -E '^(Uid|Gid|CapEff)' /proc/1/status | tr -s '\t' ' ' | tr '\n' ' ' |
    grep -q 'Uid: 1000 1000 1000 1000 Gid: 1000 1000 1000 1000 CapEff: 0000000000000000' || fail "has more rights than it needs"
}
unprivileged
[ "$(status "$base/health/ready")" = 503 ] || fail "ready before a folder was chosen"
helper '[ -z "$(ls -A /media)" ]' || fail "wrote to a folder nobody chose"
echo "ok: takes over folders owned by root, gives up its rights, and leaves the media folder alone"

[ "$(status "$base/")" = 303 ] || fail "the start page is not protected"
[ "$(status "$base/setup" -d 'username=admin&password=0123456789&confirm=0123456789')" = 303 ] || fail "setup"
[ "$(status "$base/downloads")" = 200 ] || fail "downloads page"
[ "$(status "$base/settings/folder" -X POST)" = 303 ] || fail "choosing the folder"
[ "$(status "$base/health/ready")" = 200 ] || fail "not ready with the chosen folder"
echo "ok: setup, sign-in and choosing the folder"

docker rm -f "$name" >/dev/null
start --read-only --cap-drop ALL --cap-add CHOWN --cap-add SETGID --cap-add SETUID --security-opt no-new-privileges
unprivileged
[ "$(status "$base/health/ready")" = 200 ] || fail "forgot the chosen folder"
[ "$(status "$base/settings")" = 200 ] || fail "the session or database did not survive recreation"
for _ in $(seq 60); do
  health=$(docker inspect -f '{{.State.Health.Status}}' "$name")
  [ "$health" = healthy ] && break
  sleep 0.5
done
[ "$health" = healthy ] || fail "health check says $health"
echo "ok: data survives recreation, works read-only with few capabilities, healthy"

docker exec "$name" /media-depot backup /config/backups/smoke.db || fail "backup"
helper 'test -s /config/backups/smoke.db && [ -z "$(find /config /media ! -user 1000)" ]' || fail "backup is empty, or files belong to root"
docker stop -t 10 "$name" >/dev/null
[ "$(docker inspect -f '{{.State.ExitCode}}' "$name")" = 0 ] || fail "did not shut down cleanly"
echo "ok: backup and clean shutdown"

docker rm -f "$name" >/dev/null
helper 'mv /media/.media-depot-destination /config/marker'
start --user 1000:1000 --cap-drop ALL
unprivileged
[ "$(status "$base/health/ready")" = 503 ] || fail "ready with the wrong drive"
helper 'mv /config/marker /media/.media-depot-destination'
[ "$(status "$base/health/ready")" = 200 ] || fail "did not recognize the drive again"
echo "ok: never needs root when started as user 1000, and notices a wrong drive"
