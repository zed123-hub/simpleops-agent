#!/bin/sh
# rpm/deb 卸载前（升级时不执行）：停掉服务。
set -e
case "$1" in
  0|remove|purge)
    systemctl disable --now simpleops-knowledge >/dev/null 2>&1 || true
    ;;
esac
