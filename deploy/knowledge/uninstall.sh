#!/usr/bin/env bash
# 卸载 SimpleOps Knowledge（知识库平台，以 root 执行；tar 包安装的用它，rpm/deb 安装的用包管理器卸载）。
#
#   bash /usr/share/simpleops-knowledge/deploy/uninstall.sh            停止并删除服务和程序，数据保留
#   bash /usr/share/simpleops-knowledge/deploy/uninstall.sh --purge    另外删除配置、令牌和本机数据目录
# 数据库里的库 simpleops_knowledge 不会被删（数据库是分开的，卸载不会连到数据库删东西）：
# 不要了由数据库管理员删（DROP DATABASE simpleops_knowledge;）。
set -euo pipefail
PURGE=false
[[ "${1:-}" == "--purge" ]] && PURGE=true
[[ $EUID -eq 0 ]] || { echo "请用 root 执行" >&2; exit 1; }

systemctl disable --now simpleops-knowledge 2>/dev/null || true
rm -f /etc/systemd/system/simpleops-knowledge.service
systemctl daemon-reload
rm -f /usr/bin/simpleops-knowledge /usr/bin/simpleops-knowledge-setup
rm -rf /usr/share/simpleops-knowledge

if $PURGE; then
  # 本机 Agent 用来连知识库平台的令牌也一起删掉（Agent 配置里的 knowledge 段留着，网页上会显示连不上，可以在“设定 › 知识库”断开）。
  rm -f /etc/simpleops-agent/credentials/knowledge_token
  rm -rf /var/lib/simpleops-knowledge /etc/simpleops-knowledge
  userdel simpleops-knowledge 2>/dev/null || true
  echo "已彻底卸载知识库平台（配置、令牌、本机数据）。数据库里的库 simpleops_knowledge 还在，不要了请数据库管理员删。"
else
  echo "已卸载知识库平台的程序。数据在数据库里和 /var/lib/simpleops-knowledge，配置在 /etc/simpleops-knowledge；彻底删除请加 --purge。"
fi
