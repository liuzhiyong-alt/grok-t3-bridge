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
