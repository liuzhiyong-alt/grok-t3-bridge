#!/bin/bash
# 在各平台原生构建，将通过检查的发布文件放入单独目录。
set -euo pipefail
cd "$(dirname "$0")/.."
export VERSION=${1#v}
[[ "$VERSION" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
out="$PWD/dist/release"
mkdir -p "$out"
case "$(go env GOOS)/$(go env GOARCH)" in
 darwin/arm64)
  ./scripts/build.sh dmg
  cp 'dist/Grok T3 Bridge.dmg' "$out/grok-t3-bridge-darwin-arm64.dmg"
  (cd dist && /usr/bin/zip -q -r -FS "$out/grok-t3-bridge-darwin-arm64.zip" 'Grok T3 Bridge.app')
  stage=$(mktemp -d)
  trap 'rm -rf "$stage"' EXIT
  unzip -q "$out/grok-t3-bridge-darwin-arm64.zip" -d "$stage"
  codesign --verify --deep --strict "$stage/Grok T3 Bridge.app"
  hdiutil verify "$out/grok-t3-bridge-darwin-arm64.dmg"
  command=("$stage/Grok T3 Bridge.app/Contents/MacOS/grok-t3-mcp")
  ;;
 windows/amd64)
  exe="$out/grok-t3-bridge-windows-amd64.exe"
  go build -tags production -trimpath -ldflags "-s -w -H windowsgui -X github.com/liuzhiyong-alt/grok-t3-bridge/internal/version.Current=$VERSION" -o "$exe" .
  command=("$exe" --mcp)
  ;;
 *) echo "请在目标平台构建" >&2; exit 1;;
esac
# 从真实发布包启动 stdio 入口，核实版本注入和工具协商。
printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}' '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' |
 HOME="$out" "${command[@]}" | node -e '
 const [init,list]=require("fs").readFileSync(0,"utf8").trim().split(/\r?\n/).map(JSON.parse.bind(JSON));
 if(init.result.serverInfo.version!==process.env.VERSION||!["bridge_ping","task_submit","task_list","task_get","task_followup","task_track","task_unwatch","workspace_prepare","workspace_list"].every(name=>list.result.tools.some(t=>t.name===name)))process.exit(1)'
