#!/bin/bash
# 更新 AppIcon.png 后在装有 librsvg 的 macOS 执行，生成打包使用的多尺寸 ICNS。
set -euo pipefail
cd "$(dirname "$0")/.."
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
icons="$stage/AppIcon.iconset"
mkdir "$icons"
rsvg-convert macos/AppIcon.svg -o "$stage/master.png"
for size in 16 32 128 256 512; do
  for scale in 1 2; do
    suffix=""
    if [[ "$scale" == 2 ]]; then suffix="@2x"; fi
    pixels=$((size * scale))
    sips -z "$pixels" "$pixels" "$stage/master.png" --out "$icons/icon_${size}x${size}${suffix}.png" >/dev/null
  done
done
iconutil -c icns "$icons" -o macos/AppIcon.icns

# 侧栏复用完整原稿，菜单栏在同一剪影上叠加待办点或连接异常标志。
assets=internal/desktop
sips -z 96 96 macos/AppIcon.png --out "$assets/pigeon.png" >/dev/null
rsvg-convert macos/Tray.svg -o "$assets/tray.png"
sed 's|<!-- 状态 -->|<circle cx="36" cy="8" r="5"/>|' macos/Tray.svg |
  rsvg-convert -o "$assets/pending.png"
sed 's|<!-- 状态 -->|<path d="M36 4V10M36 15H36.1" stroke="black" stroke-width="3.6" stroke-linecap="round"/>|' macos/Tray.svg |
  rsvg-convert -o "$assets/offline.png"
