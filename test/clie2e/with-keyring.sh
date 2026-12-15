#!/usr/bin/env bash
#
# Starts a private dbus session with an unlocked gnome-keyring (the Secret
# Service the CLI stores its session in on Linux), then runs the given command
# inside it with VAULTCTL_CLI_E2E=1. Used by CI and by run-in-docker.sh.

set -euo pipefail

if [ -z "${VAULTCTL_KEYRING_SESSION:-}" ]; then
  export VAULTCTL_KEYRING_SESSION=1
  exec dbus-run-session -- "$0" "$@"
fi

echo -n "clie2e-keyring" | gnome-keyring-daemon --unlock --components=secrets >/dev/null
export VAULTCTL_CLI_E2E=1
exec "$@"
