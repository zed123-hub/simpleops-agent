#!/bin/sh
# rpm/deb 卸载之前由包管理器运行：停掉服务，删掉设置时装的 systemd 单元。
# 升级时什么都不做（升级由 postinstall.sh 处理）。区分办法：
#   rpm 传进来的是卸载后还剩几个版本，0 才是真的卸载；deb 传的是 remove 或 upgrade。
set -e

case "$1" in
  0 | remove)
    systemctl disable --now simpleops-agent 2>/dev/null || true
    # 内置数据库和每日备份（只有设置时选了“内置数据库”才有）。容器删掉，数据目录留着。
    systemctl disable --now simpleops-db-backup.timer simpleops-postgres 2>/dev/null || true
    cli="$(command -v docker || command -v podman || true)"
    if [ -n "$cli" ]; then "$cli" rm -f simpleops-postgres >/dev/null 2>&1 || true; fi
    rm -f /etc/systemd/system/simpleops-agent.service /etc/systemd/system/simpleops-postgres.service \
      /etc/systemd/system/simpleops-db-backup.service /etc/systemd/system/simpleops-db-backup.timer
    ;;
esac
