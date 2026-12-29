#!/bin/bash
# 在独立构建目录组装嵌套包，按从内到外的顺序签名。
set -euo pipefail
cd "$(dirname "$0")/.."
version=${VERSION:-dev}
display=$version
if [[ "$version" == dev ]]; then display=0.0.0; fi
[[ "$display" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
flags="-s -w -X github.com/liuzhiyong-alt/grok-t3-bridge/internal/version.Current=$version"
root="$PWD/dist/Grok T3 Bridge.app"
helper="$root/Contents/Library/LoginItems/BridgeHelper.app"
signer=${SIGN_IDENTITY:--}
export MACOSX_DEPLOYMENT_TARGET=13.0
# bundle 写入公用元数据，两个入口有独立标识。
bundle() {
 mkdir -p "$1/Contents/MacOS" "$1/Contents/Resources"
 cat > "$1/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CFBundleName</key><string>Grok T3 Bridge</string>
<key>CFBundleDisplayName</key><string>Grok T3 Bridge</string>
<key>CFBundleIdentifier</key><string>$2</string>
<key>CFBundleExecutable</key><string>$3</string>
<key>CFBundleIconFile</key><string>AppIcon.icns</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleVersion</key><string>$display</string>
<key>CFBundleShortVersionString</key><string>$display</string>
<key>LSMinimumSystemVersion</key><string>13.0</string>
<key>LSUIElement</key><true/>
<key>NSHighResolutionCapable</key><true/>
</dict></plist>
PLIST
 cp macos/AppIcon.icns "$1/Contents/Resources/AppIcon.icns"
}
bundle "$root" app.grokt3.bridge 'Grok T3 Bridge'
bundle "$helper" app.grokt3.bridge.helper BridgeHelper
swiftc -target arm64-apple-macos13 -O macos/main.swift macos/PersonalAgent.swift -o "$root/Contents/MacOS/Grok T3 Bridge"
go build -ldflags "$flags" -trimpath -o "$root/Contents/MacOS/grok-t3-mcp" ./cmd/grok-t3-mcp
go build -ldflags "$flags" -trimpath -tags production -o "$helper/Contents/MacOS/BridgeHelper" .
mkdir -p "$root/Contents/Resources/bot"
cp -R bot/references bot/*.md "$root/Contents/Resources/bot/"
for f in "$root/Contents/MacOS/grok-t3-mcp" "$helper" "$root"; do
 codesign --force --options runtime --sign "$signer" "$f"
done
codesign --verify --deep --strict "$root"
if [[ ${1:-} == dmg ]]; then
 stage=$(mktemp -d)
 trap 'rm -rf "$stage"' EXIT
 ditto "$root" "$stage/Grok T3 Bridge.app"
 ln -s /Applications "$stage/Applications"
 hdiutil create -ov -volname 'Grok T3 Bridge' -srcfolder "$stage" -format UDZO 'dist/Grok T3 Bridge.dmg'
 shasum -a 256 'dist/Grok T3 Bridge.dmg' > dist/SHA256SUMS
fi
