#!/usr/bin/env bash
# 设置 demo-alertmanager 发告警邮件用的 SMTP 账号（项目管理者自己执行，密码输入时不显示）。
#
# 在演示机器上执行：
#   sudo bash monitoring/set-smtp.sh
#
# 会依次问：SMTP 服务器（例如 smtp.gmail.com:587、smtp.qq.com:465）、登录用户名、发件人地址、密码或授权码。
# 密码只写进 /opt/demo-env/monitoring/alertmanager/secrets/smtp_password（600，属主是容器用户），
# 不显示、不写日志、不进配置文件。设置完会重新加载 Alertmanager，并可以发一封测试告警邮件。
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
STATE_DIR="/opt/demo-env/monitoring"
AM_DIR="$STATE_DIR/alertmanager"

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi
if [[ ! -d "$AM_DIR" ]]; then echo "先执行 run-demo-monitoring.sh" >&2; exit 1; fi

read -r -p "SMTP 服务器和端口（如 smtp.gmail.com:587）：" smarthost
read -r -p "登录用户名（通常就是邮箱地址）：" username
read -r -p "发件人地址 [$username]：" from
from="${from:-$username}"
read -r -s -p "密码或授权码（输入时不显示）：" password; echo
if [[ -z "$smarthost" || -z "$username" || -z "$password" ]]; then echo "有必填项为空，已取消" >&2; exit 1; fi

install -d -m 750 -o 65534 -g 65534 "$AM_DIR/secrets"
umask 077
printf '%s' "$password" > "$AM_DIR/secrets/smtp_password"
unset password
chown 65534:65534 "$AM_DIR/secrets/smtp_password"
chmod 600 "$AM_DIR/secrets/smtp_password"
umask 022
cat > "$AM_DIR/smtp.env" <<ENV
SMTP_SMARTHOST="$smarthost"
SMTP_FROM="$from"
SMTP_USERNAME="$username"
ENV
chmod 644 "$AM_DIR/smtp.env"

bash "$HERE/render-alertmanager.sh" "$STATE_DIR" "$(cat "$AM_DIR/owner_email" 2>/dev/null || true)"
curl -fsS -X POST http://127.0.0.1:9193/-/reload && echo "Alertmanager 已重新加载"

read -r -p "现在发一封测试告警邮件吗？[Y/n] " yn
if [[ "${yn:-Y}" =~ ^[Yy]$ ]]; then
  bash "$HERE/../alerting/send-test-alert.sh"
fi
