#!/usr/bin/env bash
# 根账号改过密码又忘了时用（以 root 执行）：把根账号 SimpleOps 的密码恢复成 SimpleOps。
#
#   bash /usr/share/simpleops-agent/deploy/reset-root-password.sh
#
# 根账号原来的登录全部作废，之后用 SimpleOps / SimpleOps 登录。
# 不需要停服务，其他账号不受影响。能执行这个脚本的人本来就是服务器的 root，所以这里不再验证身份。
set -euo pipefail

ENV_FILE="${ENV_FILE:-/etc/simpleops-agent/simpleops.env}"
SERVICE_USER="${SERVICE_USER:-simpleops-agent}"

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi
read -r -p "把根账号 SimpleOps 的密码恢复成 SimpleOps？输入 yes 继续：" answer
if [[ "$answer" != "yes" ]]; then echo "已取消"; exit 1; fi

# 以服务账号的身份读取 simpleops.env 再运行，和服务实际运行时看到的数据库连接一致。
# 用 runuser（util-linux 自带）而不是 sudo：最小化安装的系统可能没装 sudo。
runuser -u "$SERVICE_USER" -- bash -c 'set -a; source "$1"; set +a; exec "$2" -config "$3" -reset-root-password' \
  _ "$ENV_FILE" /usr/bin/simpleops-server /etc/simpleops-agent/config.yaml
