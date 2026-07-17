#!/usr/bin/env bash
#
# CI guard: if a change touches code that compiles into the daemon binary, it
# must also bump backend-go/cmd/daemon/VERSION. Otherwise the daemon ships new
# behavior under an unchanged version and the server can never flag it as
# out-of-date (the update check compares the daemon's reported version against
# the version the server serves).
#
# Over-prompting (e.g. a protocol-only tweak that doesn't change daemon
# behavior still wants a bump) is the acceptable direction — the harmful one is
# a daemon change that silently keeps the old version.
#
# Usage: scripts/check-daemon-version-bump.sh <base-ref> <head-ref>
set -euo pipefail

base="${1:?base ref required}"
head="${2:?head ref required}"

# Paths whose changes end up in the daemon binary.
daemon_paths='^backend-go/(cmd/daemon|internal/daemonrt|internal/daemoncli|internal/capabilities|pkg/protocol)/'
version_file='backend-go/cmd/daemon/VERSION'

changed="$(git diff --name-only "${base}...${head}")"

touches_daemon=false
printf '%s\n' "$changed" | grep -Eq "$daemon_paths" && touches_daemon=true
bumped=false
printf '%s\n' "$changed" | grep -qx "$version_file" && bumped=true

if [ "$touches_daemon" = true ] && [ "$bumped" = false ]; then
  {
    echo "::error::Daemon code changed but $version_file was not bumped."
    echo "Run 'scripts/bump-daemon.sh <patch|minor|major>' and commit it, so the"
    echo "server can flag out-of-date daemons. Changed daemon files:"
    printf '%s\n' "$changed" | grep -E "$daemon_paths" | sed 's/^/  - /'
  } >&2
  exit 1
fi

echo "daemon-version guard OK (daemon touched=$touches_daemon, version bumped=$bumped)"
