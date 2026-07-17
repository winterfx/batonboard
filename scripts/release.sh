#!/usr/bin/env bash
#
# Release builder for batonboard.
#
#   - server: one self-contained binary per platform with the SPA embedded
#     (go build -tags embed_ui). No external dist dir needed at runtime;
#     it auto-creates server.db under DATA_DIR on first run.
#   - daemon: one static binary per platform (runs on each user's machine).
#
# Output: dist/<artifact> + dist/SHA256SUMS.txt
#
# Usage:
#   scripts/release.sh                     # default platform matrix
#   VERSION=v1.2.3 scripts/release.sh      # stamp a version
#   SERVER_PLATFORMS="linux/amd64" DAEMON_PLATFORMS="darwin/arm64 linux/amd64" scripts/release.sh
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
# The daemon carries its own version (cmd/daemon/VERSION, embedded via go:embed)
# so it bumps independently of the server — a server release no longer forces a
# daemon update. We copy it into dist/VERSION so the server can read back the
# version of the binaries it actually serves (config.LatestDaemonVersion).
DAEMON_VERSION="$(tr -d '[:space:]' < "$ROOT/backend-go/cmd/daemon/VERSION")"
OUT="$ROOT/dist"
EMBED_DIR="$ROOT/backend-go/internal/webui/dist"
EXT_EMBED_DIR="$ROOT/backend-go/internal/extbundle/dist"

# Servers are deployed by you (pick what you run); daemons go to end users.
SERVER_PLATFORMS="${SERVER_PLATFORMS:-linux/amd64 linux/arm64 darwin/arm64}"
DAEMON_PLATFORMS="${DAEMON_PLATFORMS:-darwin/arm64 darwin/amd64 linux/amd64 linux/arm64}"

export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"
export GOSUMDB="${GOSUMDB:-off}"
export CGO_ENABLED=0

LDFLAGS_SERVER="-s -w -X main.version=$VERSION"
# Daemon version is embedded from cmd/daemon/VERSION (not stamped here), so the
# daemon needs no version ldflag — just strip the binary.
LDFLAGS_DAEMON="-s -w"

echo "==> batonboard release $VERSION (daemon $DAEMON_VERSION)"
rm -rf "$OUT" && mkdir -p "$OUT"

# 1. Build the SPA once and stage it for embedding; stage the extension too.
echo "==> building SPA"
( cd frontend && npm install --silent && npm run build )
rm -rf "$EMBED_DIR" && cp -r frontend/dist "$EMBED_DIR"
rm -rf "$EXT_EMBED_DIR" && cp -r extension "$EXT_EMBED_DIR"
trap 'rm -rf "$EMBED_DIR" "$EXT_EMBED_DIR"' EXIT   # embed dirs are gitignored / release-only

# 2. server binaries (SPA + extension embedded).
for p in $SERVER_PLATFORMS; do
  os="${p%/*}"; arch="${p#*/}"
  bin="$OUT/batonboard-server-$os-$arch"; [ "$os" = "windows" ] && bin="$bin.exe"
  echo "==> server $os/$arch"
  ( cd backend-go && GOOS="$os" GOARCH="$arch" \
      go build -tags embed_ui,embed_extension -ldflags "$LDFLAGS_SERVER" -o "$bin" ./cmd/server )
done

# 3. daemon binaries (no embed; one static binary).
for p in $DAEMON_PLATFORMS; do
  os="${p%/*}"; arch="${p#*/}"
  bin="$OUT/batonboard-daemon-$os-$arch"; [ "$os" = "windows" ] && bin="$bin.exe"
  echo "==> daemon $os/$arch"
  ( cd backend-go && GOOS="$os" GOARCH="$arch" \
      go build -ldflags "$LDFLAGS_DAEMON" -o "$bin" ./cmd/daemon )
done

# 4. daemon version manifest — the server reads this (via DAEMON_DIST_DIR) as
# the "latest daemon" baseline to compare connected daemons against.
echo "$DAEMON_VERSION" > "$OUT/VERSION"

# 5. checksums.
echo "==> checksums"
( cd "$OUT" && shasum -a 256 * > SHA256SUMS.txt 2>/dev/null || sha256sum * > SHA256SUMS.txt )

echo "==> done. artifacts in dist/:"
ls -lh "$OUT"
