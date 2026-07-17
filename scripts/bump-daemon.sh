#!/usr/bin/env bash
#
# Bump backend-go/cmd/daemon/VERSION (semver). Run this whenever you change the
# daemon so the server flags out-of-date daemons (see the CI guard,
# scripts/check-daemon-version-bump.sh). The daemon embeds this file via
# go:embed and release.sh copies it into dist/VERSION for the server to read.
#
#   patch  bugfix, no protocol change            (1.2.3 -> 1.2.4)
#   minor  new capability, backward-compatible    (1.2.3 -> 1.3.0)
#   major  breaking / old daemons may not work     (1.2.3 -> 2.0.0)
#
# Usage: scripts/bump-daemon.sh <patch|minor|major>
set -euo pipefail

part="${1:-}"
case "$part" in
  patch | minor | major) ;;
  *) echo "usage: $0 <patch|minor|major>" >&2; exit 2 ;;
esac

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
file="$root/backend-go/cmd/daemon/VERSION"

cur="$(tr -d '[:space:]' < "$file")"
printf '%s' "$cur" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' || {
  echo "current version '$cur' is not semver MAJOR.MINOR.PATCH" >&2
  exit 1
}

IFS=. read -r major minor patch <<EOF
$cur
EOF

case "$part" in
  major) major=$((major + 1)); minor=0; patch=0 ;;
  minor) minor=$((minor + 1)); patch=0 ;;
  patch) patch=$((patch + 1)) ;;
esac

new="${major}.${minor}.${patch}"
printf '%s\n' "$new" > "$file"
echo "daemon version: $cur -> $new ($file)"
