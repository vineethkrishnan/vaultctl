#!/usr/bin/env bash
# Builds vaultctl-touchid.app: the Touch ID dialog takes its title and icon
# from the bundle the helper runs from, not from the bare executable.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
out="${1:-$here/build}"
app="$out/vaultctl-touchid.app"
version="${VAULTCTL_VERSION:-0.0.0-spike}"

rm -rf "$app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"

work="$(mktemp -d)"
for arch in arm64 x86_64; do
  swiftc -swift-version 5 -O -target "$arch-apple-macos13.0" -o "$work/vaultctl-$arch" "$here/main.swift"
done
lipo -create -output "$app/Contents/MacOS/vaultctl" "$work/vaultctl-arm64" "$work/vaultctl-x86_64"
rm -rf "$work"

iconset="$(mktemp -d)/vaultctl.iconset"
mkdir -p "$iconset"
for size in 16 32 128 256 512; do
  sips -z "$size" "$size" "$repo/mobile/assets/icon.png" --out "$iconset/icon_${size}x${size}.png" >/dev/null
  if [ "$size" -le 256 ]; then
    double=$((size * 2))
    sips -z "$double" "$double" "$repo/mobile/assets/icon.png" --out "$iconset/icon_${size}x${size}@2x.png" >/dev/null
  fi
done
iconutil -c icns "$iconset" -o "$app/Contents/Resources/vaultctl.icns"
rm -rf "$(dirname "$iconset")"

cat >"$app/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleIdentifier</key><string>in.vinelab.vaultctl.touchid</string>
  <key>CFBundleName</key><string>vaultctl</string>
  <key>CFBundleDisplayName</key><string>vaultctl</string>
  <key>CFBundleExecutable</key><string>vaultctl</string>
  <key>CFBundleIconFile</key><string>vaultctl</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>$version</string>
  <key>CFBundleVersion</key><string>$version</string>
  <key>LSUIElement</key><true/>
  <key>LSMinimumSystemVersion</key><string>13.0</string>
</dict>
</plist>
PLIST

codesign --force --sign - "$app"
echo "$app"
