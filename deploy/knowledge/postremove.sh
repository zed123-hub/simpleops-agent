#!/bin/sh
# rpm/deb 卸载后（升级时不执行）：删掉 systemd 单元。数据、配置和数据库保留，彻底删除见 deploy/uninstall.sh --purge 的说明。
set -e
case "$1" in
  0|remove|purge)
    rm -f /etc/systemd/system/simpleops-knowledge.service
    systemctl daemon-reload >/dev/null 2>&1 || true
    echo "SimpleOps Knowledge 已卸载。数据在数据库里和 /var/lib/simpleops-knowledge，配置在 /etc/simpleops-knowledge，需要时手动删除。"
    ;;
esac
