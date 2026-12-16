#!/bin/sh
# rpm/deb 卸载之前由包管理器运行：停掉服务，删掉设置时装的 systemd 单元。
# 升级时什么都不做（升级由 postinstall.sh 处理）。区分办法：
#   rpm 传进来的是卸载后还剩几个版本，0 才是真的卸载；deb 传的是 remove 或 upgrade。
set -e

case "$1" in
  0 | remove)
    systemctl disable --now simpleops-agent 2>/dev/null || true
    rm -f /etc/systemd/system/simpleops-agent.service
    ;;
esac
