#!/bin/sh
# rpm/deb 卸载之后由包管理器运行：只告诉管理员还留着什么。
# 数据和凭据不自动删：里面有会话、知识库和数据库备份，误删了找不回来。
set -e

case "$1" in
  0 | remove)
    systemctl daemon-reload 2>/dev/null || true
    cat <<'TIP'

SimpleOps Agent 的程序已卸载。下面这些没有删，重新安装后可以接着用：

    /etc/simpleops-agent          配置 config.yaml 和凭据（安装令牌、数据库连接串、交给 Agent 的私钥）
    /var/lib/simpleops-agent      数据（资源登记、加密的 Key、数据库备份）
    /var/lib/simpleops-postgres   内置数据库的数据（选了内置数据库才有）

确定不要了再手动删除：
    rm -rf /etc/simpleops-agent /var/lib/simpleops-agent /var/lib/simpleops-postgres
    userdel simpleops-agent

管理者在各台主机上为 Agent 建的只读账号不归 Agent 管，请自行删除。
TIP
    ;;
esac
