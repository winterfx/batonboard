#!/usr/bin/env bash
# Build a double-clickable macOS Open Kanban.app (local, ad-hoc signed).
#
# Produces dist/Open Kanban.app with the SPA embedded (-tags embed_ui) so the
# bundle is self-contained — no FRONTEND_DIR needed at runtime. This is the
# unsigned/ad-hoc local build; Developer ID signing + notarization for
# distribution is a separate step.
#
# Usage:  scripts/build-desktop-app.sh
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
APP_NAME="Open Kanban"
BUNDLE_ID="app.batonboard.desktop"
VERSION="${VERSION:-0.0.1}"
EXE="batonboard"

APP="$REPO/dist/$APP_NAME.app"
CONTENTS="$APP/Contents"

# Go proxy for this environment (proxy.golang.org/sum.golang.org are blocked).
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"
export GOSUMDB="${GOSUMDB:-off}"
export CGO_ENABLED=1

echo "==> 1/5  Building the SPA"
( cd "$REPO/frontend" && npm install --silent && npm run build )

echo "==> 2/5  Embedding the SPA into the binary (-tags embed_ui)"
rm -rf "$REPO/backend-go/internal/webui/dist"
cp -r "$REPO/frontend/dist" "$REPO/backend-go/internal/webui/dist"
# Always clean the gitignored embed dir, even on build failure.
trap 'rm -rf "$REPO/backend-go/internal/webui/dist"' EXIT

echo "==> 3/5  Compiling the Wails desktop binary"
rm -rf "$APP"
mkdir -p "$CONTENTS/MacOS" "$CONTENTS/Resources"
( cd "$REPO/backend-go" && go build -tags "wails embed_ui" \
    -ldflags "-X main.version=$VERSION" \
    -o "$CONTENTS/MacOS/$EXE" ./cmd/desktop )

echo "==> 3.5/5  Installing app icon (if present)"
# dist/icon-source.png is a 1024x1024 squircle PNG. Build an .icns from it so
# the bundle shows a real icon in Finder/Dock instead of the generic one.
ICON_LINE=""
if [[ -f "$REPO/dist/icon-source.png" ]]; then
  SET="$(mktemp -d)/icon.iconset"; mkdir -p "$SET"
  for s in 16 32 128 256 512; do
    sips -z "$s" "$s" "$REPO/dist/icon-source.png" --out "$SET/icon_${s}x${s}.png" >/dev/null
    d=$((s * 2)); sips -z "$d" "$d" "$REPO/dist/icon-source.png" --out "$SET/icon_${s}x${s}@2x.png" >/dev/null
  done
  iconutil -c icns "$SET" -o "$CONTENTS/Resources/icon.icns"
  ICON_LINE='    <key>CFBundleIconFile</key>        <string>icon</string>'
  echo "    icon installed"
else
  echo "    no dist/icon-source.png — using the generic app icon"
fi

echo "==> 4/5  Writing Info.plist"
cat > "$CONTENTS/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CFBundleName</key>            <string>$APP_NAME</string>
    <key>CFBundleDisplayName</key>     <string>$APP_NAME</string>
    <key>CFBundleExecutable</key>      <string>$EXE</string>
    <key>CFBundleIdentifier</key>      <string>$BUNDLE_ID</string>
    <key>CFBundleVersion</key>         <string>$VERSION</string>
    <key>CFBundleShortVersionString</key><string>$VERSION</string>
    <key>CFBundlePackageType</key>     <string>APPL</string>
$ICON_LINE
    <key>LSMinimumSystemVersion</key>  <string>13.0</string>
    <key>LSApplicationCategoryType</key><string>public.app-category.productivity</string>
    <key>NSHighResolutionCapable</key> <true/>
</dict>
</plist>
PLIST
printf 'APPL????' > "$CONTENTS/PkgInfo"

echo "==> 5/5  Ad-hoc code signing"
# Ad-hoc (-) sign so the embedded WebKit/hardened bits load cleanly. Locally
# built apps carry no quarantine attribute, so Gatekeeper won't block this;
# distribution still needs a Developer ID identity + notarization.
codesign --force --deep --sign - "$APP"

echo
echo "Built: $APP"
echo "Open with:  open \"$APP\"     (or double-click it in Finder)"
