#!/usr/bin/env bash
# 给 demo-alertmanager 直接发一条测试告警，用来确认告警邮件（以后还有 SimpleOps Agent 的告警接收）是否通。
# 不需要真的制造故障。告警 5 分钟后自动结束，会再收到一封“已恢复”邮件。
#
#   bash alerting/send-test-alert.sh
set -euo pipefail
AM="${AM:-http://127.0.0.1:9193}"
now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
ends=$(date -u -d '+5 min' +%Y-%m-%dT%H:%M:%SZ)
curl -fsS -X POST -H 'Content-Type: application/json' "$AM/api/v2/alerts" -d "[{
  \"labels\": {\"alertname\": \"DemoTestAlert\", \"severity\": \"warning\", \"instance\": \"localhost:9100\", \"project\": \"demo\", \"environment\": \"dev\"},
  \"annotations\": {\"summary\": \"测试告警（不是真实故障）\", \"description\": \"用 send-test-alert.sh 手工发出，用来确认告警通知是否送达。5 分钟后自动恢复。\"},
  \"startsAt\": \"$now\", \"endsAt\": \"$ends\"
}]"
echo "已发送测试告警 DemoTestAlert。大约 30 秒后发出邮件（Alertmanager 的 group_wait），5 分钟后自动恢复。"
echo "查看：$AM/#/alerts"
