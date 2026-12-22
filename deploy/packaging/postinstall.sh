#!/bin/sh
# rpm/deb 安装或升级之后由包管理器运行。包管理器运行脚本时不能提问，所以分两种情况：
#   新装：只建好运行服务的系统账号，然后提示管理员运行 simpleops-agent-setup（启动服务、打印网址；数据库在网页上接）。
#   升级：以前设置过（已经有 /etc/simpleops-agent/config.yaml），直接重新运行设置脚本：
#         更新 systemd 服务、重启服务。数据库表结构的变化在服务启动时自动执行。
set -e

SERVICE_USER=simpleops-agent

if ! id "$SERVICE_USER" >/dev/null 2>&1; then
  useradd --system --no-create-home --shell /sbin/nologin --comment "SimpleOps Agent service" "$SERVICE_USER"
fi

if [ -f /etc/simpleops-agent/config.yaml ]; then
  echo "SimpleOps Agent：检测到已有配置，按升级处理。"
  # 设置失败不让整个安装事务失败（包已经装上了），只把原因和补救办法说清楚。
  if ! bash /usr/share/simpleops-agent/deploy/install.sh </dev/null; then
    echo
    echo "SimpleOps Agent：新版本的程序已经装好，但升级后的设置没有完成（原因见上面的输出）。"
    echo "处理好以后请运行：sudo simpleops-agent-setup"
  fi
else
  cat <<'TIP'

SimpleOps Agent 的程序已经装好，还差一步设置（启动服务，打印网址）：

    sudo simpleops-agent-setup

设置完成后会打印网址，用浏览器打开，按上手引导接模型、登记这台机器。
TIP
fi
