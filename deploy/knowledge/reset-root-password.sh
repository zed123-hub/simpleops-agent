#!/usr/bin/env bash
# 知识库平台的根账号改过密码又忘了时用（以 root 执行）：把根账号 SimpleOps 的密码恢复成 SimpleOps。
# 只影响知识库平台（和 SimpleOps Agent 的账号是分开的）。根账号原来的登录全部作废。
set -euo pipefail
[[ $EUID -eq 0 ]] || { echo "请用 root 执行" >&2; exit 1; }
read -r -p "把知识库平台根账号 SimpleOps 的密码恢复成 SimpleOps？输入 yes 继续：" answer
[[ "$answer" == "yes" ]] || { echo "已取消"; exit 1; }
runuser -u simpleops-knowledge -- bash -c 'set -a; source "$1"; set +a; exec "$2" -config "$3" -reset-root-password' \
  _ /etc/simpleops-knowledge/knowledge.env /usr/bin/simpleops-knowledge /etc/simpleops-knowledge/config.yaml
