#!/usr/bin/env bash
# 从标准输入读取大模型 API Key，写入 /etc/simpleops-agent/simpleops.env，不在屏幕和日志里显示。
#
# 用法（以 root 执行）：
#   在服务器上手动输入：  bash set-model-key.sh        （输入时不回显，回车结束）
#   从别的机器传过去：    printf '%s' "$MODEL_API_KEY" | ssh <服务器> "sudo bash /usr/share/simpleops-agent/deploy/set-model-key.sh"
set -euo pipefail

ENV_FILE="/etc/simpleops-agent/simpleops.env"

if [[ -t 0 ]]; then
  read -r -s -p "请输入模型 API Key：" KEY
  echo
else
  read -r KEY || true
fi
KEY="$(printf '%s' "$KEY" | tr -d '\r\n[:space:]')"
if [[ -z "$KEY" ]]; then
  echo "没有读到 API Key，未做修改" >&2
  exit 1
fi

install -d -m 750 -o root -g simpleops-agent /etc/simpleops-agent
touch "$ENV_FILE"
# 删除旧的那一行，再追加新的。
grep -v '^SIMPLEOPS_MODEL_API_KEY=' "$ENV_FILE" > "$ENV_FILE.tmp" || true
printf 'SIMPLEOPS_MODEL_API_KEY=%s\n' "$KEY" >> "$ENV_FILE.tmp"
mv "$ENV_FILE.tmp" "$ENV_FILE"
chown root:simpleops-agent "$ENV_FILE"
chmod 640 "$ENV_FILE"
echo "模型 API Key 已写入 $ENV_FILE（长度 ${#KEY}）。重启服务后生效：systemctl restart simpleops-agent"
