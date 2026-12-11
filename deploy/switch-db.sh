#!/usr/bin/env bash
# 更换数据库地址（以 root 执行）：网页上“知识库 › 设置 › 存储位置”或“设定 › 数据库”进不去时用，和网页走同一套——
# 测试 → 手输库名确认 → 重启服务 → 启动时先试新地址，不成功自动换回原来的地址。
#
#   bash /usr/share/simpleops-agent/deploy/switch-db.sh status    现在用的库、安装时的地址、上一个地址、最近一次切换
#   bash /usr/share/simpleops-agent/deploy/switch-db.sh test      只测试一个新地址
#   bash /usr/share/simpleops-agent/deploy/switch-db.sh switch    换到新地址
#   bash /usr/share/simpleops-agent/deploy/switch-db.sh back      换回上一个地址
#   bash /usr/share/simpleops-agent/deploy/switch-db.sh install   回到安装时的地址（/etc/simpleops-agent/credentials/db_url）
#
# 连接串在提示时输入，不显示、不写进命令行和日志。新地址用数据目录里的 secret.key 加密，存在
# /var/lib/simpleops-agent/database.json，优先于安装时的 db_url（那个文件不改，随时可以 install 回去）。
# 不复制数据：要把现在的数据带过去，先按手册“更换数据库地址”一节导出、导入，再来换地址。
set -euo pipefail

ENV_FILE="${ENV_FILE:-/etc/simpleops-agent/simpleops.env}"
SERVICE_USER="${SERVICE_USER:-simpleops-agent}"
SERVICE="${SERVICE:-simpleops-agent}"
CMD="${1:-}"

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi

# run 以服务账号的身份读取 simpleops.env 再运行 simpleops-server -db-switch …（和服务运行时看到的配置、数据目录一致）。
run() {
  runuser -u "$SERVICE_USER" -- bash -c 'set -a; source "$1"; set +a; shift; exec "$@"' \
    _ "$ENV_FILE" /usr/bin/simpleops-server -config /etc/simpleops-agent/config.yaml "$@"
}

# read_conn 读新地址的连接串（输入时不显示）。提示写到 stderr，连接串写到 stdout 给调用方接住。
read_conn() {
  local url
  read -r -s -p "新数据库的连接串（postgres://账号:密码@主机:端口/库名?sslmode=…，输入时不显示）：" url
  echo >&2
  if [[ -z "$url" ]]; then echo "没有输入连接串" >&2; exit 1; fi
  printf '%s\n' "$url"
}

# restart_and_wait 重启服务，等它试完新地址，显示结果。
restart_and_wait() {
  echo "正在重启服务（正在进行的回答会被中断，大约 10～30 秒网页连不上）……"
  systemctl restart "$SERVICE"
  run -db-switch wait
}

case "$CMD" in
  status)
    run -db-switch status
    ;;
  test)
    conn="$(read_conn)"
    printf '%s\n' "$conn" | run -db-switch test
    ;;
  switch)
    conn="$(read_conn)"
    printf '%s\n' "$conn" | run -db-switch test
    echo
    echo "换过去以后：服务连新库，现在这个库的数据原样留着（随时可以 back 换回来）；资源登记存在本机文件里，不跟着换。"
    read -r -p "确认更换，请手动输入新库的库名：" db
    printf '%s\n' "$conn" | run -db-switch stage -confirm-db "$db"
    unset conn
    restart_and_wait
    ;;
  back)
    run -db-switch status
    echo
    read -r -p "换回上一个地址，请手动输入上一个地址的库名确认：" db
    run -db-switch back -confirm-db "$db" < /dev/null
    restart_and_wait
    ;;
  install)
    run -db-switch status
    echo
    read -r -p "回到安装时的地址（/etc/simpleops-agent/config.yaml 引用的 db_url）？输入 yes 继续：" answer
    if [[ "$answer" != "yes" ]]; then echo "已取消"; exit 1; fi
    run -db-switch install
    systemctl restart "$SERVICE"
    sleep 5
    if ! systemctl is-active --quiet "$SERVICE"; then
      echo "服务没起来，请看：journalctl -u $SERVICE -n 50" >&2
      exit 1
    fi
    run -db-switch status
    ;;
  *)
    sed -n '2,13p' "$0" | sed 's/^# \{0,1\}//'
    exit 1
    ;;
esac
