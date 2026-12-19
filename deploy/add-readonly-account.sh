#!/usr/bin/env bash
# 给 SimpleOps Agent 建一个只读的 SSH 账号（首次使用引导第 2 步给出的那条命令就是运行它）。
#
# Agent 的安装脚本不会自己建账号：给不给 Agent 账号、给什么权限，由这台机器的管理员决定。
# 管理员看过下面的做法、用 root 运行这个脚本，才算把这台机器交给 Agent 查看。
#
# 做了什么（只读安全的第一道防线；第二道是 Agent 自己的只读命令规则）：
#   - 建账号 simpleops_ro（已有就沿用）：没有密码、没有 sudo，只能用 Agent 生成的那把钥匙登录；
#   - 只允许从指定地址登录（默认 127.0.0.1 和 ::1，也就是 Agent 和这台机器是同一台），
#     并禁止端口转发、交互终端；
#   - 加入 systemd-journal 组（有这个组时），可以用 journalctl 看系统日志（只读）；
#   - 把公钥加进 authorized_keys（已经有同一把就不重复加，不动别的钥匙）。
#
# 用法（以 root 运行；公钥原样贴在后面，不用加引号）：
#   bash add-readonly-account.sh ssh-ed25519 AAAA... simpleops-agent@simpleops-01
#   bash add-readonly-account.sh --from 10.0.0.2 ssh-ed25519 AAAA... simpleops-agent@simpleops-01   # 别的服务器：只允许 Agent 那台机器的地址
#   bash add-readonly-account.sh --user ops_ro ssh-ed25519 AAAA...                               # 换个账号名
#
# 撤销：删掉 ~simpleops_ro/.ssh/authorized_keys 里对应的那一行，或者 userdel -r simpleops_ro。
set -euo pipefail

USER_NAME="simpleops_ro"
ALLOWED_FROM="127.0.0.1,::1"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --from) ALLOWED_FROM="${2:?--from 后面要写允许登录的来源地址，逗号分隔}"; shift 2 ;;
    --user) USER_NAME="${2:?--user 后面要写账号名}"; shift 2 ;;
    -h|--help) sed -n '2,20p' "$0"; exit 0 ;;
    --) shift; break ;;
    *) break ;;
  esac
done
PUBLIC_KEY="$*"

if [[ $EUID -ne 0 ]]; then
  echo "请用 root 运行（例如在命令前加 sudo）" >&2
  exit 1
fi
if [[ ! "$PUBLIC_KEY" =~ ^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521))\ [A-Za-z0-9+/=]+(\ [A-Za-z0-9@._-]+)?$ ]]; then
  echo "公钥的格式不对：请把网页上显示的那一行公钥原样贴在命令后面（以 ssh-ed25519 开头）" >&2
  exit 1
fi
if [[ ! "$USER_NAME" =~ ^[a-z_][a-z0-9_-]{0,31}$ ]]; then
  echo "账号名的格式不对：$USER_NAME" >&2
  exit 1
fi
if [[ ! "$ALLOWED_FROM" =~ ^[0-9A-Fa-f.:,/*]+$ ]]; then
  echo "来源地址的格式不对：$ALLOWED_FROM（写 IP 地址，多个用逗号分隔）" >&2
  exit 1
fi

# 1. 账号（已存在就沿用，不改它的密码；新建的不设密码，只能用钥匙登录）。
if id "$USER_NAME" >/dev/null 2>&1; then
  echo "账号 $USER_NAME 已经有了，沿用。"
  if id -nG "$USER_NAME" | tr ' ' '\n' | grep -qxE 'wheel|sudo|root|admin|docker|lxd|disk'; then
    echo "注意：$USER_NAME 在管理员组里（$(id -nG "$USER_NAME")；docker、lxd、disk 组等同 root），这不是只读账号。请换一个账号名（--user），或者把它移出管理员组。" >&2
    exit 1
  fi
else
  useradd --create-home --shell /bin/bash --comment "SimpleOps Agent read-only" "$USER_NAME"
  # 密码设成“*”：任何密码都登录不了。不用 passwd -l：锁定（“!”开头）的账号在 sshd 设了 UsePAM no 时连钥匙也登录不了。
  # 已有的账号不动它的密码。
  usermod -p '*' "$USER_NAME"
  echo "已建账号 $USER_NAME。"
fi

# 2. 能看系统日志（只读）。
if getent group systemd-journal >/dev/null; then
  usermod -aG systemd-journal "$USER_NAME"
fi

# 3. 授权公钥，加上来源地址和禁止转发、终端的限制。已经有同一把钥匙就不重复加。
HOME_DIR="$(getent passwd "$USER_NAME" | cut -d: -f6)"
KEYS="$HOME_DIR/.ssh/authorized_keys"
install -d -m 700 -o "$USER_NAME" -g "$USER_NAME" "$HOME_DIR/.ssh"
touch "$KEYS"
KEY_BODY="$(echo "$PUBLIC_KEY" | awk '{print $2}')"
if grep -qF "$KEY_BODY" "$KEYS"; then
  echo "这把公钥已经加过了，不重复加。"
else
  echo "from=\"${ALLOWED_FROM}\",no-port-forwarding,no-X11-forwarding,no-agent-forwarding,no-pty ${PUBLIC_KEY}" >> "$KEYS"
  echo "已加入公钥（只允许从 ${ALLOWED_FROM} 登录）。"
fi
chown "$USER_NAME:$USER_NAME" "$KEYS"
chmod 600 "$KEYS"

# 4. SELinux 开着时，修正 .ssh 目录的安全标签，否则 sshd 读不了 authorized_keys。
if command -v restorecon >/dev/null; then
  restorecon -R "$HOME_DIR/.ssh" || true
fi

# 5. 看一眼 sshd 的设置会不会挡住这个账号（只提示，不改 sshd 的配置）。
if command -v sshd >/dev/null; then
  SSHD="$(sshd -T 2>/dev/null || true)"
  if echo "$SSHD" | grep -qi '^pubkeyauthentication no'; then
    echo "注意：sshd 关掉了钥匙登录（PubkeyAuthentication no），Agent 会登录不上。" >&2
  fi
  for directive in allowusers allowgroups; do
    line="$(echo "$SSHD" | grep -i "^$directive " || true)"
    if [[ -n "$line" ]] && ! echo "$line" | grep -qwE "$USER_NAME|systemd-journal"; then
      echo "注意：sshd 设置了 ${line}，$USER_NAME 可能被挡住；需要的话请管理员把它加进去。" >&2
    fi
  done
fi

echo
echo "好了：账号 $USER_NAME 只能用这把钥匙、从 ${ALLOWED_FROM} 登录，没有 sudo。回到网页点“测试连接”。"
