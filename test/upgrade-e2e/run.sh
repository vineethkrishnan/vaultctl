#!/usr/bin/env bash
# End-to-end test of the updater against a real Docker engine: a good
# upgrade, a broken release that damages the database and must be rolled
# back with the data restored, and an upgrade to a missing version.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
cd "$here"
compose=(docker compose -f compose.yml)
registry=localhost:5055/vaultctl
token=upe2e-updater-token-0123456789abcdef
arch="$(docker version --format '{{.Server.Arch}}')"

cleanup() {
  if [ "${KEEP:-0}" != 1 ]; then
    "${compose[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
    docker rm -f upe2e-api-previous >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

fail() { echo "FAIL: $*" >&2; "${compose[@]}" logs --tail 40 >&2 || true; exit 1; }
psql_db() { docker exec upe2e-db psql -U vaultctl -d vaultctl -qAtc "$1"; }
app_version() { docker inspect --format '{{index .Config.Labels "org.opencontainers.image.version"}}' upe2e-api; }
updater() { curl -fsS -H "Authorization: Bearer $token" "$@"; }

wait_for() {
  local what="$1" check="$2" tries="${3:-60}"
  for _ in $(seq "$tries"); do
    if eval "$check" >/dev/null 2>&1; then return 0; fi
    sleep 2
  done
  fail "timed out waiting for $what"
}

upgrade_to() {
  local target="$1"
  updater -X POST -H 'Content-Type: application/json' -d "{\"targetVersion\":\"$target\"}" http://127.0.0.1:18090/v1/upgrades >/dev/null
  for _ in $(seq 120); do
    state="$(updater http://127.0.0.1:18090/v1/status | python3 -c 'import json,sys; print(json.load(sys.stdin)["state"])')"
    [ "$state" != running ] && { echo "$state"; return; }
    sleep 2
  done
  fail "upgrade to $target never finished"
}

echo "== build test images ($arch)"
mkdir -p bin
for version in 1.0.0 1.1.0; do
  (cd "$repo" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -X github.com/vineethkrishnan/vaultctl/internal/presenters/cli.Version=$version" \
    -o "$here/bin/vaultctl-$version" ./cmd/server)
done
"${compose[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
"${compose[@]}" up -d registry >/dev/null
wait_for registry "curl -fsS http://127.0.0.1:5055/v2/" 30
for version in 1.0.0 1.1.0; do
  docker build -q -f Dockerfile.app --build-arg VERSION=$version -t $registry:$version . >/dev/null
  docker push -q $registry:$version >/dev/null
done
docker tag $registry:1.0.0 $registry:latest && docker push -q $registry:latest >/dev/null
docker build -q -f Dockerfile.broken --build-arg VERSION=1.2.0 -t $registry:1.2.0 . >/dev/null
docker push -q $registry:1.2.0 >/dev/null

echo "== start 1.0.0 with the updater"
"${compose[@]}" up -d vaultctl-db vaultctl vaultctl-updater >/dev/null
wait_for "1.0.0 healthy" '[ "$(docker inspect --format "{{.State.Health.Status}}" upe2e-api)" = healthy ]'
wait_for "updater" "curl -fsS http://127.0.0.1:18090/healthz"
psql_db "CREATE TABLE upgrade_marker(v text); INSERT INTO upgrade_marker VALUES ('before-upgrades')"
[ "$(app_version)" = 1.0.0 ] || fail "expected 1.0.0, got $(app_version)"

echo "== unauthenticated calls are refused"
code="$(curl -s -o /dev/null -w '%{http_code}' -X POST -d '{"targetVersion":"1.1.0"}' http://127.0.0.1:18090/v1/upgrades)"
[ "$code" = 401 ] || fail "unauthenticated upgrade returned $code"

echo "== good upgrade 1.0.0 -> 1.1.0"
state="$(upgrade_to 1.1.0)"
[ "$state" = succeeded ] || fail "expected succeeded, got $state: $(updater http://127.0.0.1:18090/v1/status)"
[ "$(app_version)" = 1.1.0 ] || fail "app runs $(app_version) after upgrade"
docker exec upe2e-api /usr/local/bin/vaultctl --version | grep -q 1.1.0 || fail "binary not 1.1.0"
[ "$(psql_db 'SELECT v FROM upgrade_marker')" = before-upgrades ] || fail "marker lost by a good upgrade"
docker inspect upe2e-api-previous >/dev/null 2>&1 && fail "previous container not removed"
api_before="$(docker inspect --format '{{.Id}}' upe2e-api)"
"${compose[@]}" up -d vaultctl >/dev/null 2>&1
[ "$(docker inspect --format '{{.Id}}' upe2e-api)" = "$api_before" ] || fail "docker compose up recreated the upgraded container"
[ "$(app_version)" = 1.1.0 ] || fail "docker compose up moved the server off 1.1.0"

echo "== broken release 1.1.0 -> 1.2.0 must roll back"
psql_db "INSERT INTO upgrade_marker VALUES ('written-on-1.1.0')"
state="$(upgrade_to 1.2.0)"
status="$(updater http://127.0.0.1:18090/v1/status)"
[ "$state" = rolled_back ] || fail "expected rolled_back, got $state: $status"
echo "$status" | grep -q 'broken release' || fail "failure log of the broken container not captured"
wait_for "1.1.0 healthy again" '[ "$(docker inspect --format "{{.State.Health.Status}}" upe2e-api)" = healthy ]'
[ "$(app_version)" = 1.1.0 ] || fail "app runs $(app_version) after rollback"
latest_version="$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.version"}}' $registry:latest)"
[ "$latest_version" = 1.1.0 ] || fail "latest points at $latest_version after rollback"
[ "$(docker inspect --format '{{.Id}}' upe2e-api)" = "$api_before" ] || fail "rollback did not reuse the previous container"
rows="$(psql_db 'SELECT count(*) FROM upgrade_marker')" || fail "marker table not restored"
[ "$rows" = 2 ] || fail "expected 2 marker rows after restore, got $rows"
[ -n "$(docker exec upe2e-db psql -U vaultctl -d postgres -qAtc "SELECT datname FROM pg_database WHERE datname LIKE 'vaultctl_failed_%'")" ] || fail "damaged database copy not kept"
docker inspect upe2e-api-previous >/dev/null 2>&1 && fail "previous container left behind after rollback"

echo "== upgrade to a missing version aborts without touching the server"
state="$(upgrade_to 9.9.9)"
[ "$state" = aborted ] || fail "expected aborted, got $state"
[ "$(docker inspect --format '{{.Id}}' upe2e-api)" = "$api_before" ] || fail "server container replaced on an aborted upgrade"
[ "$(docker inspect --format '{{.State.Running}}' upe2e-api)" = true ] || fail "server stopped on an aborted upgrade"

echo "PASS: upgrade, rollback with database restore, abort"
