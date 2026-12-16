#!/usr/bin/env bash
# 卸载 SimpleOps Agent（以 root 执行，tar 包安装的用它；rpm/deb 安装的用包管理器卸载）。
# 只删除安装脚本放的东西，不碰机器上的其他服务。
# 项目管理者为 Agent 创建的账号（例如主机上的只读账号）不归 Agent 管，不会被删除。
#
#   bash /usr/share/simpleops-agent/deploy/uninstall.sh            停止并删除服务和程序
#   bash /usr/share/simpleops-agent/deploy/uninstall.sh --purge    另外删除配置、凭据和本机数据目录
# 数据库里的库 simpleops 不会被删（数据库是分开的，卸载不会连到数据库删东西）：
# 不要了由数据库管理员删（DROP DATABASE simpleops;）。
set -euo pipefail
PURGE=false
[[ "${1:-}" == "--purge" ]] && PURGE=true
if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi

systemctl disable --now simpleops-agent 2>/dev/null || true
rm -f /etc/systemd/system/simpleops-agent.service
systemctl daemon-reload
rm -f /usr/bin/simpleops-server /usr/bin/simpleops-check /usr/bin/simpleops-agent-setup
rm -rf /usr/share/simpleops-agent

if $PURGE; then
  rm -rf /var/lib/simpleops-agent /etc/simpleops-agent
  userdel simpleops-agent 2>/dev/null || true
  echo "已彻底卸载（配置、凭据、本机数据）。数据库里的库 simpleops 还在，不要了请数据库管理员删。"
else
  echo "已卸载程序。数据在数据库里和 /var/lib/simpleops-agent，配置和凭据保留在 /etc/simpleops-agent；彻底删除请加 --purge。"
fi
echo "提醒：管理者为 Agent 创建的账号（例如主机上的 simpleops_ro）请由管理者自行删除。"
