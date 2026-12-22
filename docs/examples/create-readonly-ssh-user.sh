#!/usr/bin/env bash
# 【给项目管理者参考】在被管理的主机上，为 SimpleOps Agent 创建一个只读账号。
#
# Agent 的安装脚本不会执行它：给不给 Agent 账号、给什么权限，由项目管理者决定。
# 这个脚本只是一种推荐做法，管理者也可以按自己公司的规范创建。
#
# 推荐做法的要点（只读安全的第一道防线）：
#   - 账号没有密码、没有 sudo，只能用指定的密钥登录；
#   - 只允许从 Agent 所在的地址登录，禁止端口转发和交互终端；
#   - 加入 systemd-journal 组，可以用 journalctl 查看系统日志（只读）。
#
# 完整流程（以 root 执行）：
#   1. 生成一对密钥（在管理者自己的机器上）：
#        ssh-keygen -t ed25519 -N "" -C "simpleops-agent" -f ./vm-01_ed25519
#   2. 在被管理的主机上创建账号，授权公钥，限定来源地址（Agent 服务器的 IP）：
#        bash create-readonly-ssh-user.sh "$(cat ./vm-01_ed25519.pub)" "192.0.2.10"
#      Agent 和被管理的主机是同一台机器时，来源地址写 "127.0.0.1,::1"。
#   3. 在 Agent 服务器上保存私钥，然后删掉本地的私钥文件：
#        bash /usr/share/simpleops-agent/deploy/set-credential.sh vm-01_ed25519 < ./vm-01_ed25519
#   4. 在 inventory.json 里登记这台主机，credential_ref 写
#        "file:/etc/simpleops-agent/credentials/vm-01_ed25519"
#
# 用法：
#   bash create-readonly-ssh-user.sh "<公钥内容>" "<允许登录的来源地址，逗号分隔>" [账号名，默认 simpleops_ro]
set -euo pipefail

PUBLIC_KEY="${1:?请传入公钥内容}"
ALLOWED_FROM="${2:?请传入允许登录的来源地址，例如 192.0.2.10 或 127.0.0.1,::1}"
USER_NAME="${3:-simpleops_ro}"

if [[ $EUID -ne 0 ]]; then
  echo "请用 root 执行" >&2
  exit 1
fi

# 1. 创建账号（已存在就沿用，不动它的密码）。
if ! id "$USER_NAME" >/dev/null 2>&1; then
  useradd --create-home --shell /bin/bash --comment "SimpleOps read-only" "$USER_NAME"
  # 密码设成“*”：任何密码都登录不了，只能用密钥。不用 passwd -l：锁定的账号在 sshd 设了 UsePAM no 时连密钥也登录不了。
  usermod -p '*' "$USER_NAME"
  echo "已创建账号 $USER_NAME"
else
  echo "账号 $USER_NAME 已经有了，沿用，不改它的密码"
fi

# 2. 允许读取系统日志。
if getent group systemd-journal >/dev/null; then
  usermod -aG systemd-journal "$USER_NAME"
fi

# 3. 授权公钥，并加上限制条件。
HOME_DIR="$(getent passwd "$USER_NAME" | cut -d: -f6)"
install -d -m 700 -o "$USER_NAME" -g "$USER_NAME" "$HOME_DIR/.ssh"
RESTRICTIONS="from=\"${ALLOWED_FROM}\",no-port-forwarding,no-X11-forwarding,no-agent-forwarding,no-pty"
echo "${RESTRICTIONS} ${PUBLIC_KEY}" > "$HOME_DIR/.ssh/authorized_keys"
chown "$USER_NAME:$USER_NAME" "$HOME_DIR/.ssh/authorized_keys"
chmod 600 "$HOME_DIR/.ssh/authorized_keys"

# 4. SELinux 开启时，修正 .ssh 目录的安全标签，否则 sshd 读不了 authorized_keys。
if command -v restorecon >/dev/null; then
  restorecon -R "$HOME_DIR/.ssh" || true
fi

echo "账号 $USER_NAME 已就绪：仅允许从 ${ALLOWED_FROM} 用对应的私钥登录。"
