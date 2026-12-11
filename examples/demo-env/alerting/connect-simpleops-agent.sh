#!/usr/bin/env bash
# 把演示项目的告警接到 SimpleOps Agent（项目管理者做的事，以 root 执行）。
#
# 做完以后，demo-alertmanager 的每条告警除了发邮件给负责人，还会推给 Agent；
# Agent 收到后新建一条“故障”、自动调查；调查结论发给谁，在 Agent 网页“设定 › 通知”加渠道、
# “资源管理”环境卡片上设通知规则（这个脚本不管通知）。
#
# 步骤：
#   1. 生成一个随机的推送令牌（不显示），存两份：
#        Agent 用来校验：/etc/simpleops-agent/credentials/alert_webhook_demo（640 root:simpleops-agent）
#        Alertmanager 推送时带上：/opt/demo-env/monitoring/alertmanager/secrets/simpleops_webhook_token（600，容器用户）
#      已经有令牌时沿用，不会换掉。
#   2. 在 Agent 的资源登记里登记告警来源（register-monitoring.py），重启 Agent；
#   3. 重新生成 Alertmanager 配置（加一个推给 Agent 的接收者），检查后重新加载；
#   4. 用一个不带令牌的请求确认 Agent 的接收地址在工作（应被拒绝，返回 401）。
#
# 用法：bash connect-simpleops-agent.sh
#   环境变量 AGENT_URL 可改 Agent 地址（默认 http://127.0.0.1:18800，Alertmanager 和 Agent 在同一台机器上）。
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
STATE_DIR="/opt/demo-env/monitoring"
AM_DIR="$STATE_DIR/alertmanager"
AGENT_URL="${AGENT_URL:-http://127.0.0.1:18800}"
AGENT_TOKEN="/etc/simpleops-agent/credentials/alert_webhook_demo"
AM_TOKEN="$AM_DIR/secrets/simpleops_webhook_token"
SOURCE_PATH="/api/v1/alerts/demo/dev/demo-alertmanager"   # 项目 / 环境 / 告警来源 id，和 inventory.demo.json 一致
ALERTMANAGER_IMAGE="${ALERTMANAGER_IMAGE:-prom/alertmanager:v0.35.1}"

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi
if [[ ! -d "$AM_DIR" ]]; then echo "没找到 $AM_DIR，请先执行 monitoring/run-demo-monitoring.sh" >&2; exit 1; fi
if ! id simpleops-agent >/dev/null 2>&1; then echo "这台机器上没有安装 SimpleOps Agent" >&2; exit 1; fi

echo "== 1. 推送令牌"
install -d -m 750 -o root -g simpleops-agent /etc/simpleops-agent/credentials
if [[ ! -s "$AGENT_TOKEN" ]]; then
  umask 077
  head -c 32 /dev/urandom | base64 | tr -d '/+=\n' > "$AGENT_TOKEN.tmp"
  chown root:simpleops-agent "$AGENT_TOKEN.tmp"
  chmod 640 "$AGENT_TOKEN.tmp"
  mv "$AGENT_TOKEN.tmp" "$AGENT_TOKEN"
  echo "已生成新令牌（不显示）"
else
  echo "沿用已有令牌"
fi
cat "$AGENT_TOKEN" > "$AM_TOKEN"
chown 65534:65534 "$AM_TOKEN"
chmod 600 "$AM_TOKEN"
echo "$AGENT_URL$SOURCE_PATH" > "$AM_DIR/simpleops_webhook_url"
chmod 644 "$AM_DIR/simpleops_webhook_url"

echo "== 2. 在 Agent 里登记告警来源和通知对象"
python3 "$ROOT/register-monitoring.py"
systemctl restart simpleops-agent
for _ in $(seq 1 20); do   # 重启后要等一两秒端口才起来，等待期间的连接失败不用显示
  curl -fsS -o /dev/null "$AGENT_URL/healthz" 2>/dev/null && break
  sleep 1
done
curl -fsS -o /dev/null "$AGENT_URL/healthz" || { echo "Agent 没有启动起来，看日志：journalctl -u simpleops-agent -n 50" >&2; exit 1; }

echo "== 3. Alertmanager 加上推给 Agent 的接收者"
bash "$ROOT/monitoring/render-alertmanager.sh" "$STATE_DIR" "$(cat "$AM_DIR/owner_email" 2>/dev/null || true)"
docker run --rm --entrypoint amtool -v "$AM_DIR:/etc/alertmanager:ro,z" \
  "$ALERTMANAGER_IMAGE" check-config /etc/alertmanager/alertmanager.yml
curl -fsS -X POST http://127.0.0.1:9193/-/reload && echo "Alertmanager 已重新加载"

echo "== 4. 确认接收地址在工作"
code="$(curl -s -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{}' "$AGENT_URL$SOURCE_PATH")"
if [[ "$code" == "401" ]]; then
  echo "不带令牌的请求被拒绝（401），接收地址正常。"
else
  echo "预期 401，实际 $code，请检查 Agent 日志：journalctl -u simpleops-agent -n 50" >&2
  exit 1
fi
echo
echo "完成。之后每条告警都会推给 Agent。想马上试一下：bash $HERE/send-test-alert.sh"
echo "或者演练一个真实故障：bash $HERE/drill.sh port 3"
