#!/usr/bin/env bash
# 一键设置演示告警的发信：用你自己的一个邮箱当“发信邮箱”，另一个邮箱当“收件人”，模拟项目自己的告警邮件。
# 不需要自己搭邮件服务器。
#
# 在演示机器上执行（授权码输入时不显示）：
#   sudo bash setup-mail.sh
#
# 只问三样：发信邮箱、它的授权码（或应用专用密码）、收件人。SMTP 服务器按邮箱后缀自动填。
# 步骤：
#   1. 先用这些设置真的发一封测试邮件，发不出去就什么都不改（可以重输授权码）；
#   2. 发成功后写入演示项目的 demo-alertmanager（先备份）：告警邮件（端口挂、CPU/内存/磁盘高……）→ 收件人；
#   3. 可以再发一条测试告警，走一遍完整流程。
#
# SimpleOps Agent 的调查结论邮件不在这里设：在 Agent 网页“设定 › 通知”里加一个邮件渠道（可以用同一个发信邮箱
# 和授权码），再到“资源管理”的环境卡片上设通知规则。这个脚本不改 Agent 的任何东西。
#
# 授权码只存在演示 Alertmanager 的一个权限 600 的文件里，不显示、不写日志、不进配置文件。
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEMO_STATE="/opt/demo-env/monitoring"
AM_DIR="$DEMO_STATE/alertmanager"

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi
if [[ ! -t 0 ]]; then echo "需要在终端里输入授权码，请用 ssh -t 执行" >&2; exit 1; fi
command -v python3 >/dev/null || { echo "需要 python3（用来试发邮件）" >&2; exit 1; }

valid_email() { [[ "$1" =~ ^[^@[:space:],\"]+@[^@[:space:],\"]+\.[^@[:space:],\"]+$ ]]; }

# ---- 1. 发信邮箱，按后缀自动填 SMTP ----
echo "== 发信邮箱 =="
echo "用来“发”告警邮件的那个邮箱（建议用不常用的那个，例如 QQ/163 邮箱或另一个 Gmail）。"
read -r -p "发信邮箱：" sender
sender="$(echo "$sender" | tr -d '[:space:]')"
valid_email "$sender" || { echo "邮箱格式不对：$sender" >&2; exit 1; }
domain="$(echo "${sender##*@}" | tr '[:upper:]' '[:lower:]')"

host="" port="" hint=""
case "$domain" in
  gmail.com|googlemail.com)
    host="smtp.gmail.com" port=587
    hint="Gmail 要用“应用专用密码”（16 位，不是登录密码）：先开两步验证，再到 https://myaccount.google.com/apppasswords 生成。" ;;
  qq.com|foxmail.com|vip.qq.com)
    host="smtp.qq.com" port=465
    hint="QQ 邮箱要用“授权码”（不是 QQ 密码）：网页版 QQ 邮箱 › 设置 › 账号与安全 › 安全设置 › 开启 SMTP 服务，按提示生成。" ;;
  163.com|126.com|yeah.net)
    host="smtp.$domain" port=465
    hint="网易邮箱要用“授权码”（不是登录密码）：网页版邮箱 › 设置 › POP3/SMTP/IMAP › 开启 SMTP 服务，按提示生成。" ;;
  *)
    echo "不认识 $domain 的发信服务器，请手工填写（可在邮箱的帮助页面搜“SMTP”）。"
    read -r -p "SMTP 服务器（如 smtp.example.com）：" host
    read -r -p "端口（465 = SSL，587 = STARTTLS）[465]：" port
    port="${port:-465}"
    hint="多数邮箱要用“授权码”或“应用专用密码”，不是登录密码。" ;;
esac
host="$(echo "$host" | tr -d '[:space:]')"
if [[ -z "$host" || ! "$port" =~ ^[0-9]+$ ]]; then echo "服务器或端口不对" >&2; exit 1; fi
echo "发信服务器：$host:$port"

# ---- 2. 收件人（默认沿用现在的告警收件人） ----
current_to=""
[[ -s "$AM_DIR/owner_email" ]] && current_to="$(tr -d '[:space:]' < "$AM_DIR/owner_email")"
echo
echo "== 收件人 =="
echo "用来“收”邮件的邮箱（项目负责人），多个用英文逗号分隔。"
read -r -p "收件人${current_to:+ [$current_to]}：" recipients
recipients="$(echo "${recipients:-$current_to}" | tr -d '[:space:]')"
[[ -n "$recipients" ]] || { echo "收件人不能为空" >&2; exit 1; }
IFS=',' read -r -a rcpt_list <<< "$recipients"
for r in "${rcpt_list[@]}"; do valid_email "$r" || { echo "收件人格式不对：$r" >&2; exit 1; }; done
if [[ ",$recipients," == *",$sender,"* ]]; then
  echo "提示：收件人里包含发信邮箱本身，有的邮箱会把“自己发给自己”的信直接放进已发送，不进收件箱。"
fi

# ---- 3. 授权码 + 试发（失败可重输，最多 3 次） ----
PWFILE="$(mktemp /root/.setup-mail.XXXXXX)"
chmod 600 "$PWFILE"
trap 'rm -f "$PWFILE"' EXIT

# 试发脚本：配置从环境变量传入，授权码从文件读，不出现在命令行参数里（ps 看不到）。
send_test() {
  MAIL_HOST="$host" MAIL_PORT="$port" MAIL_USER="$sender" MAIL_TO="$recipients" MAIL_PWFILE="$PWFILE" \
  python3 - <<'PY'
import os, smtplib, socket, ssl, sys, time
from email.header import Header
from email.mime.text import MIMEText
from email.utils import formataddr, formatdate, make_msgid

host, port, user = os.environ["MAIL_HOST"], int(os.environ["MAIL_PORT"]), os.environ["MAIL_USER"]
to = [a for a in os.environ["MAIL_TO"].split(",") if a]
with open(os.environ["MAIL_PWFILE"], encoding="utf-8") as f:
    password = f.read()

body = ("这是 SimpleOps 演示环境的发信测试邮件，收到说明发信设置正确。\n\n"
        "发信邮箱：%s\n发信服务器：%s:%d\n时间：%s\n\n"
        "接下来告警邮件和 Agent 的故障调查结论都会从这个邮箱发出。" % (user, host, port, time.strftime("%Y-%m-%d %H:%M:%S %Z")))
msg = MIMEText(body, "plain", "utf-8")
msg["Subject"] = Header("【SimpleOps 演示】发信测试", "utf-8")
msg["From"] = formataddr((str(Header("SimpleOps 演示", "utf-8")), user))
msg["To"] = ", ".join(to)
msg["Date"] = formatdate(localtime=True)
msg["Message-ID"] = make_msgid()

ctx = ssl.create_default_context()
try:
    if port == 465:
        server = smtplib.SMTP_SSL(host, port, timeout=20, context=ctx)
    else:
        server = smtplib.SMTP(host, port, timeout=20)
        server.ehlo()
        server.starttls(context=ctx)
        server.ehlo()
    server.login(user, password)
    server.sendmail(user, to, msg.as_string())
    server.quit()
except smtplib.SMTPAuthenticationError as e:
    print("登录被拒绝（%s）：多半是填了登录密码而不是授权码 / 应用专用密码，或者邮箱还没开启 SMTP 服务。" % e.smtp_code, file=sys.stderr)
    sys.exit(2)
except smtplib.SMTPRecipientsRefused as e:
    print("收件人被拒绝：%s" % ", ".join(e.recipients), file=sys.stderr)
    sys.exit(4)
except smtplib.SMTPException as e:  # 要写在 OSError 前面：SMTPException 也是 OSError 的子类
    print("发信失败：%s" % e, file=sys.stderr)
    sys.exit(1)
except OSError as e:  # 超时、连接被拒、DNS 解析失败、证书不对等
    print("连不上 %s:%d（%s）：检查网络，或者这台机器出网的这个端口被拦了。" % (host, port, e), file=sys.stderr)
    sys.exit(3)
print("测试邮件已发出：%s → %s" % (user, ", ".join(to)))
PY
}

echo
echo "== 授权码 =="
echo "$hint"
sent=0
for attempt in 1 2 3; do
  read -r -s -p "发信邮箱的授权码 / 应用专用密码（输入时不显示）：" password; echo
  if [[ -z "$password" ]]; then echo "没有输入，已取消" >&2; exit 1; fi
  printf '%s' "$password" > "$PWFILE"
  unset password
  echo "正在试发……"
  set +e; send_test; code=$?; set -e
  if [[ $code -eq 0 ]]; then sent=1; break; fi
  [[ $code -eq 2 && $attempt -lt 3 ]] && { echo "请重新输入。"; continue; }
  break
done
if [[ $sent -ne 1 ]]; then echo "试发没有成功，什么都没有改。" >&2; exit 1; fi
echo "请到收件箱（也看看垃圾邮件）确认收到“【SimpleOps 演示】发信测试”。"

echo
read -r -p "把这套发信设置写入演示告警吗？[Y/n] " yn
if [[ ! "${yn:-Y}" =~ ^[Yy]$ ]]; then echo "已取消，什么都没有改。"; exit 0; fi

# ---- 4a. 演示项目的 demo-alertmanager ----
if [[ -d "$AM_DIR" ]]; then
  echo
  echo "== 演示告警（demo-alertmanager）=="
  for f in smtp.env owner_email secrets/smtp_password; do
    [[ -f "$AM_DIR/$f" ]] && cp -p "$AM_DIR/$f" "$AM_DIR/$f.bak.$(date +%Y%m%d%H%M%S)"
  done
  install -d -m 750 -o 65534 -g 65534 "$AM_DIR/secrets"
  install -m 600 -o 65534 -g 65534 "$PWFILE" "$AM_DIR/secrets/smtp_password"
  cat > "$AM_DIR/smtp.env" <<ENV
SMTP_SMARTHOST="$host:$port"
SMTP_FROM="$sender"
SMTP_USERNAME="$sender"
ENV
  chmod 644 "$AM_DIR/smtp.env"
  echo "$recipients" > "$AM_DIR/owner_email"
  bash "$HERE/monitoring/render-alertmanager.sh" "$DEMO_STATE" "$recipients"
  if curl -fsS -X POST http://127.0.0.1:9193/-/reload >/dev/null; then
    echo "已更新并重新加载：告警邮件 $sender → $recipients"
  else
    echo "配置已写入，但 demo-alertmanager 重新加载失败，请检查它是否在运行（run-demo-monitoring.sh）" >&2
  fi
else
  echo "没有找到演示告警（$AM_DIR），跳过。装好后再执行一次本脚本即可。"
fi

# ---- 4b. SimpleOps Agent 的通知：只提示，不改 ----
echo
echo "== SimpleOps Agent 的调查结论邮件 =="
echo "在 Agent 网页“设定 › 通知”里加一个邮件渠道（服务器 $host:$port，发信邮箱 $sender，授权码同上），"
echo "再到“资源管理”里 demo/dev 环境卡片上设通知规则（调查完成 → 这个渠道 → $recipients）。"

# ---- 5. 走一遍完整流程 ----
echo
if [[ -d "$AM_DIR" ]]; then
  read -r -p "现在发一条测试告警，走一遍完整流程吗？[Y/n] " yn
  if [[ "${yn:-Y}" =~ ^[Yy]$ ]]; then
    bash "$HERE/alerting/send-test-alert.sh"
    echo "大约 30 秒后收到告警邮件；Agent 接入了告警、也设了通知规则的话，会自动调查，1～3 分钟后再收到一封调查结论邮件。"
    echo "5 分钟后告警自动恢复，会再收到一封“已恢复”。"
  fi
fi
echo "完成。"
