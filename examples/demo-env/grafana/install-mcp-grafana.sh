#!/usr/bin/env bash
# 扮演“项目管理者提供 MCP 服务”：安装 Grafana 官方的 mcp-grafana 到 /usr/local/bin。
# 从 GitHub 官方发布页下载，并用发布页的校验文件核对 SHA256。
# 虚拟机下载 GitHub 太慢时，可以先把校验文件和安装包放到一个目录，用 SRC_DIR=目录 指定（同样会核对哈希）。
set -euo pipefail
VERSION="${VERSION:-2.5.0}"
SRC_DIR="${SRC_DIR:-}"
if [[ -n "$SRC_DIR" ]]; then SRC_DIR="$(cd "$SRC_DIR" && pwd)"; fi   # 转成绝对路径，下面会切换目录
BASE="https://github.com/grafana/mcp-grafana/releases/download/v${VERSION}"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
cd "$WORK"

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi
# fetch 文件名：有 SRC_DIR 时从本地复制，否则从发布页下载。
fetch() {
  if [[ -n "$SRC_DIR" ]]; then cp "$SRC_DIR/$1" "./$2"; else curl -fsSLo "$2" "$BASE/$1"; fi
}
fetch "mcp-grafana_${VERSION}_checksums.txt" checksums.txt
ASSET="$(awk '{print $2}' checksums.txt | grep -E '_Linux_x86_64\.tar\.gz$' | head -n1)"
if [[ -z "$ASSET" ]]; then echo "校验文件里没有找到 Linux x86_64 的安装包" >&2; cat checksums.txt >&2; exit 1; fi
fetch "$ASSET" "$ASSET"
grep " ${ASSET}\$" checksums.txt | sha256sum -c -
tar xzf "$ASSET"
install -m 755 mcp-grafana /usr/local/bin/mcp-grafana
echo "已安装 /usr/local/bin/mcp-grafana（v${VERSION}，哈希校验通过）"
