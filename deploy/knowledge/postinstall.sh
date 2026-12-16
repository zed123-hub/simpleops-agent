#!/bin/sh
# rpm/deb 安装或升级之后由包管理器运行：新装只建系统账号并提示运行 simpleops-knowledge-setup；升级直接重跑设置。
set -e
if ! id simpleops-knowledge >/dev/null 2>&1; then
  useradd --system --no-create-home --shell /sbin/nologin --comment "SimpleOps Knowledge service" simpleops-knowledge
fi
if [ -f /etc/simpleops-knowledge/config.yaml ]; then
  echo "SimpleOps Knowledge：检测到已有配置，按升级处理。"
  if ! bash /usr/share/simpleops-knowledge/deploy/install.sh </dev/null; then
    echo
    echo "SimpleOps Knowledge：新版本的程序已经装好，但升级后的设置没有完成（原因见上面的输出）。处理好以后请运行：sudo simpleops-knowledge-setup"
  fi
else
  cat <<'TIP'

SimpleOps Knowledge（知识库平台）的程序已经装好，还差一步设置（选数据库、启动服务）：

    sudo simpleops-knowledge-setup

TIP
fi
