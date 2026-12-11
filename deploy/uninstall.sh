#!/usr/bin/env bash
# 卸载 SimpleOps Agent（以 root 执行，tar 包安装的用它；rpm/deb 安装的用包管理器卸载）。
# 只删除安装脚本放的东西，不碰机器上的其他服务。
# 项目管理者为 Agent 创建的账号（例如主机上的只读账号）不归 Agent 管，不会被删除。
#
#   bash /usr/share/simpleops-agent/deploy/uninstall.sh            停止并删除服务和程序
#   bash /usr/share/simpleops-agent/deploy/uninstall.sh --purge    另外删除数据库（会话、知识库）、备份和凭据
# 用的是外部数据库时，库里的数据由数据库管理员处理（卸载不会连到外部数据库删东西）。
set -euo pipefail
PURGE=false
[[ "${1:-}" == "--purge" ]] && PURGE=true
if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi

systemctl disable --now simpleops-agent 2>/dev/null || true
# 内置数据库（只有安装时选了“内置”才有）：停掉服务、删掉容器；数据目录不加 --purge 时保留。
systemctl disable --now simpleops-db-backup.timer simpleops-postgres 2>/dev/null || true
CLI="$(command -v docker || command -v podman || true)"
[[ -n "$CLI" ]] && "$CLI" rm -f simpleops-postgres >/dev/null 2>&1 || true
rm -f /etc/systemd/system/simpleops-agent.service /etc/systemd/system/simpleops-postgres.service \
  /etc/systemd/system/simpleops-db-backup.service /etc/systemd/system/simpleops-db-backup.timer
systemctl daemon-reload
rm -f /usr/bin/simpleops-server /usr/bin/simpleops-check /usr/bin/simpleops-agent-setup
rm -rf /usr/share/simpleops-agent

if $PURGE; then
  rm -rf /var/lib/simpleops-agent /var/lib/simpleops-postgres /etc/simpleops-agent
  userdel simpleops-agent 2>/dev/null || true
  echo "已彻底卸载（含数据库、备份和凭据）。数据库镜像没有删，需要时自己执行 docker rmi <镜像名>。"
else
  echo "已卸载程序。数据保留在 /var/lib/simpleops-agent（含数据库备份 backups/），内置数据库的数据在 /var/lib/simpleops-postgres，"
  echo "配置和凭据保留在 /etc/simpleops-agent；彻底删除请加 --purge。"
fi
echo "提醒：管理者为 Agent 创建的账号（例如主机上的 simpleops_ro）请由管理者自行删除。"
