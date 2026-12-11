#!/usr/bin/env bash
# 生成 demo-alertmanager 的配置 alertmanager.yml（由 run-demo-monitoring.sh 和 set-smtp.sh 调用）。
#
#   bash render-alertmanager.sh <状态目录> <告警收件人>
#
# SMTP 设置来自 <状态目录>/alertmanager/smtp.env（服务器、发件人、用户名，不含密码），
# 密码在 <状态目录>/alertmanager/secrets/smtp_password，配置里只写文件路径，不写密码本身。
# 没有 SMTP 设置或收件人时，生成一个不发邮件的配置（告警只在 Alertmanager 页面里看）。
#
# 接入 SimpleOps Agent 后（alerting/connect-simpleops-agent.sh 写入 <状态目录>/alertmanager/simpleops_webhook_url
# 和 secrets/simpleops_webhook_token），每条告警同时推给 Agent，Agent 自动调查后把结论发给负责人。
set -euo pipefail
STATE_DIR="$1"
OWNER_EMAIL="${2:-}"
AM_DIR="$STATE_DIR/alertmanager"
OUT="$AM_DIR/alertmanager.yml"

SMTP_SMARTHOST="" SMTP_FROM="" SMTP_USERNAME=""
# shellcheck disable=SC1091
[[ -f "$AM_DIR/smtp.env" ]] && source "$AM_DIR/smtp.env"
SIMPLEOPS_WEBHOOK_URL=""
if [[ -f "$AM_DIR/simpleops_webhook_url" && -f "$AM_DIR/secrets/simpleops_webhook_token" ]]; then
  SIMPLEOPS_WEBHOOK_URL="$(cat "$AM_DIR/simpleops_webhook_url")"
fi

{
  echo "# 由 render-alertmanager.sh 生成，不要手工修改。改收件人或 SMTP 请重新执行 run-demo-monitoring.sh / set-smtp.sh。"
  if [[ -n "$SMTP_SMARTHOST" && -f "$AM_DIR/secrets/smtp_password" ]]; then
    cat <<YAML
global:
  smtp_smarthost: "$SMTP_SMARTHOST"
  smtp_from: "$SMTP_FROM"
  smtp_auth_username: "$SMTP_USERNAME"
  smtp_auth_password_file: /etc/alertmanager/secrets/smtp_password
  smtp_require_tls: true
YAML
  fi
  cat <<'YAML'
templates:
  - /etc/alertmanager/templates/*.tmpl

route:
  receiver: owner
  group_by: [alertname, instance]
  group_wait: 30s        # 同一组的告警等 30 秒再一起发
  group_interval: 2m
  repeat_interval: 4h    # 一直没恢复的告警，4 小时提醒一次
YAML
  if [[ -n "$SIMPLEOPS_WEBHOOK_URL" ]]; then
    cat <<'YAML'
  routes:
    # 每条告警先推给 SimpleOps Agent（continue: true 表示推完继续往下匹配），再发邮件给负责人。
    - receiver: simpleops-agent
      group_wait: 10s
      continue: true
    - receiver: owner
YAML
  fi
  cat <<'YAML'

receivers:
  - name: owner
YAML
  if [[ -n "$SMTP_SMARTHOST" && -f "$AM_DIR/secrets/smtp_password" && -n "$OWNER_EMAIL" ]]; then
    cat <<YAML
    email_configs:
      - to: "$OWNER_EMAIL"
        send_resolved: true
        headers:
          Subject: '{{ template "demo.email.subject" . }}'
        html: '{{ template "demo.email.html" . }}'
YAML
  else
    echo "    # 还没有设置 SMTP 或收件人，暂不发邮件"
  fi
  if [[ -n "$SIMPLEOPS_WEBHOOK_URL" ]]; then
    cat <<YAML
  - name: simpleops-agent
    webhook_configs:
      - url: "$SIMPLEOPS_WEBHOOK_URL"
        send_resolved: true          # 恢复通知也推，Agent 会在故障上标“告警已恢复”
        max_alerts: 50
        http_config:
          authorization:
            type: Bearer
            credentials_file: /etc/alertmanager/secrets/simpleops_webhook_token
YAML
  fi
} > "$OUT.tmp"
chmod 644 "$OUT.tmp"
mv "$OUT.tmp" "$OUT"
echo "已生成 $OUT（$( [[ -n "$SMTP_SMARTHOST" && -n "$OWNER_EMAIL" ]] && echo "发邮件给 $OWNER_EMAIL" || echo "暂不发邮件")$( [[ -n "$SIMPLEOPS_WEBHOOK_URL" ]] && echo "，并推送给 SimpleOps Agent")）"
