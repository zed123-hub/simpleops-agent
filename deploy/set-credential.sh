#!/usr/bin/env bash
# 把项目管理者交来的凭据（私钥、密码、令牌）保存给 Agent 使用，不在屏幕和日志里显示。
#
# 保存位置：/etc/simpleops-agent/credentials/<名称>，只有 root 能写、只有服务账号 simpleops-agent 能读。
# 保存后在 inventory.json 里写成 "credential_ref": "file:/etc/simpleops-agent/credentials/<名称>"。
#
# 用法（以 root 执行）：
#   bash set-credential.sh vm-01_ed25519 < /path/to/私钥        从文件读取（私钥这类多行内容用这种方式）
#   bash set-credential.sh grafana_token                         手动输入（不回显，回车结束）
set -euo pipefail

NAME="${1:?请传入凭据名称，例如 vm-01_ed25519}"
DIR="/etc/simpleops-agent/credentials"
if [[ ! "$NAME" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]]; then
  echo "名称只能用字母、数字和 . _ -" >&2
  exit 1
fi
if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi

install -d -m 750 -o root -g simpleops-agent "$DIR"
TARGET="$DIR/$NAME"
TMP="$(mktemp "$DIR/.tmp.XXXXXX")"
trap 'rm -f "$TMP"' EXIT

if [[ -t 0 ]]; then
  read -r -s -p "请输入凭据内容：" VALUE
  echo
  printf '%s' "$VALUE" > "$TMP"
else
  cat > "$TMP"
fi
if [[ ! -s "$TMP" ]]; then
  echo "没有读到内容，未做修改" >&2
  exit 1
fi

chown root:simpleops-agent "$TMP"
chmod 640 "$TMP"
mv "$TMP" "$TARGET"
trap - EXIT
echo "已保存到 $TARGET（$(wc -c < "$TARGET") 字节）。"
echo "在 inventory.json 里写成：\"credential_ref\": \"file:$TARGET\""
