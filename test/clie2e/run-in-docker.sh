#!/usr/bin/env bash
#
# Runs the CLI end-to-end suite inside a throwaway Linux container next to a
# throwaway postgres, so a developer on macOS never touches the real keychain.
# Usage: test/clie2e/run-in-docker.sh [extra go test args, e.g. -run TestItemLifecycle]

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
GO_VERSION="$(awk '/^go /{print $2}' "$REPO_ROOT/go.mod")"
NAME="vaultctl-clie2e-$$"
NETWORK="$NAME-net"

cleanup() {
  docker rm -f "$NAME-pg" >/dev/null 2>&1 || true
  docker network rm "$NETWORK" >/dev/null 2>&1 || true
}
trap cleanup EXIT

docker network create "$NETWORK" >/dev/null
docker run -d --rm --name "$NAME-pg" --network "$NETWORK" \
  -e POSTGRES_USER=vaultctl -e POSTGRES_PASSWORD=vaultctl -e POSTGRES_DB=vaultctl \
  postgres:16 >/dev/null

docker run --rm --network "$NETWORK" \
  -v "$REPO_ROOT:/src" -w /src \
  -v vaultctl-clie2e-gomod:/go/pkg/mod \
  -v vaultctl-clie2e-gocache:/root/.cache/go-build \
  -e VAULTCTL_DB_HOST="$NAME-pg" \
  "golang:${GO_VERSION}" \
  bash -c '
    set -euo pipefail
    apt-get update -qq >/dev/null
    apt-get install -y -qq gnome-keyring dbus postgresql-client procps >/dev/null
    until pg_isready -h "$VAULTCTL_DB_HOST" -U vaultctl >/dev/null 2>&1; do sleep 1; done
    exec test/clie2e/with-keyring.sh go test -tags clie2e -count=1 -v ./test/clie2e/ "$@"
  ' bash "$@"
