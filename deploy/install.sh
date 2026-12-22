#!/usr/bin/env bash
# SimpleOps Agent 安装脚本：在 Linux 服务器上安装或升级（以 root 执行），可以重复执行，已有的配置和凭据不会被覆盖。
#
#   tar 包：  tar xzf simpleops-agent-linux-amd64.tar.gz && cd simpleops-agent-linux-amd64 && sudo bash deploy/install.sh
#   rpm/deb： 包管理器已经把文件放好，运行 sudo simpleops-agent-setup（就是这个脚本）
#
# 三种包装出来的位置一样：
#   /usr/bin/simpleops-server                 程序（网页已经编在里面）；simpleops-check 是指向它的链接，用来做预检
#   /usr/share/simpleops-agent                脚本（deploy/）、使用手册（docs/manual/）、配置模板（configs/）
#   /etc/simpleops-agent                      配置 config.yaml、环境变量 simpleops.env、交给 Agent 的凭据 credentials/
#   /var/lib/simpleops-agent                  数据：资源登记 inventory.json、加密的 Key、网页上接的数据库地址（加密）
#
# 它做的事：
#   1. 创建运行服务的系统账号 simpleops-agent；
#   2. 放好程序和配置（已有的 config.yaml 不动），建好只有“默认项目 / 默认环境”的资源登记；
#   3. 生成安装令牌（只给服务器上的脚本调用接口用；网页用账号登录，根账号 SimpleOps / SimpleOps）；
#   4. 数据库：不碰。Agent 和数据库是分开的，和一般的应用程序一样（见 setup-db.sh）；
#   5. 安装 systemd 服务并启动（没接数据库、没有模型 API Key 也启动）。
#
# 装好以后用浏览器打开脚本最后打印的网址（默认端口 18800），用默认管理员 SimpleOps / SimpleOps 登录：
# 第一页“连接数据库”（填 PostgreSQL 的地址、专属账号、密码，测试，保存；库 simpleops 由 Agent 自己建）→
# 首次使用引导：接模型 → 登记这台机器（引导会给一条建只读账号的命令，由管理员自己运行）→ 问第一个问题。
#
# 它不会做的事（这些属于被管理的项目，由项目管理者决定）：
#   - 不安装任何中间件（Grafana、Prometheus……），也不安装数据库：PostgreSQL 由你们自己装（单机试用也一样，见使用手册）；
#   - 不在任何主机上创建账号（包括这台机器）：只读账号由管理员看过说明后自己建，
#     引导里给出的命令就是运行 add-readonly-account.sh；钥匙由 Agent 在网页上生成，只显示公钥；
#   - 不改防火墙：开着防火墙时只打印放行端口的命令。
set -euo pipefail

PACKAGE_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN_DIR="/usr/bin"
SHARE_DIR="/usr/share/simpleops-agent"
CONF_DIR="/etc/simpleops-agent"
DATA_DIR="/var/lib/simpleops-agent"
CONFIG="$CONF_DIR/config.yaml"
ENV_FILE="$CONF_DIR/simpleops.env"
SERVICE_USER="simpleops-agent"

step() { echo; echo "==> $*"; }

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi

step "1. 系统账号 $SERVICE_USER"
if ! id "$SERVICE_USER" >/dev/null 2>&1; then
  useradd --system --no-create-home --shell /sbin/nologin --comment "SimpleOps Agent service" "$SERVICE_USER"
fi

step "2. 程序和配置"
if [[ "$PACKAGE_DIR" == "$SHARE_DIR" ]]; then
  # rpm/deb：包管理器已经把程序放到 $BIN_DIR、把脚本和模板放到 $SHARE_DIR，这里不用复制。
  [[ -x "$BIN_DIR/simpleops-server" ]] || { echo "没找到 $BIN_DIR/simpleops-server，请重新安装 simpleops-agent 这个包" >&2; exit 1; }
else
  # tar 包：从解压出来的目录复制过去。发布的 tar 包里程序在最上层；源码里 make build 编出来的在 bin/。
  BIN_SRC="$PACKAGE_DIR"
  [[ -x "$BIN_SRC/simpleops-server" ]] || BIN_SRC="$PACKAGE_DIR/bin"
  [[ -x "$BIN_SRC/simpleops-server" ]] || { echo "没找到 simpleops-server，请在解压后的安装包目录里执行 bash deploy/install.sh" >&2; exit 1; }
  install -m 755 "$BIN_SRC/simpleops-server" "$BIN_DIR/"
  # 预检命令和服务是同一个程序，看用哪个名字启动。从旧版本升级时，这里把原来单独的那个程序换成链接。
  ln -sfn simpleops-server "$BIN_DIR/simpleops-check"
  install -d -m 755 "$SHARE_DIR"
  rm -rf "$SHARE_DIR/deploy" "$SHARE_DIR/docs" "$SHARE_DIR/configs"
  cp -r "$PACKAGE_DIR/deploy" "$PACKAGE_DIR/docs" "$PACKAGE_DIR/configs" "$SHARE_DIR/"
  cp "$PACKAGE_DIR"/{LICENSE,NOTICE,THIRD_PARTY_LICENSES} "$SHARE_DIR/"
  # 解压时的权限跟着当时的 umask 走，这里统一成 root 可写、别人只读（脚本会以 root 运行，不能让别人改）。
  chown -R root:root "$SHARE_DIR"
  chmod -R u=rwX,go=rX "$SHARE_DIR"
  # 和 rpm/deb 一样提供 simpleops-agent-setup 这个命令，以后改设置、升级后重跑都用它。
  install -m 755 "$PACKAGE_DIR/deploy/packaging/simpleops-agent-setup" "$BIN_DIR/simpleops-agent-setup"
  echo "程序已放到 $BIN_DIR，脚本和手册在 $SHARE_DIR"
fi

# 配置目录只有 root 能写、只有 simpleops-agent 能读：
#   config.yaml 服务配置；simpleops.env 安装令牌、模型 Key 等环境变量；credentials/ 管理者交来的私钥、密码文件。
install -d -m 750 -o root -g "$SERVICE_USER" "$CONF_DIR" "$CONF_DIR/credentials"
FRESH_CONFIG=false
if [[ -f "$CONFIG" ]]; then
  echo "保留已有的 $CONFIG（新版本的模板在 $SHARE_DIR/configs/config.default.yaml，有新配置项时对照着加）"
else
  install -m 640 -o root -g "$SERVICE_USER" "$SHARE_DIR/configs/config.default.yaml" "$CONFIG"
  FRESH_CONFIG=true
fi
install -d -m 750 -o "$SERVICE_USER" -g "$SERVICE_USER" "$DATA_DIR"

# 资源登记放在数据目录里（服务账号可写），网页“资源管理”才能增删改。
INVENTORY="$DATA_DIR/inventory.json"
if [[ ! -f "$INVENTORY" ]]; then
  # 新装：只有“默认项目 / 默认环境”，时区用这台机器的，系统语言不是中文时用英文名字。
  # 这台机器本身在网页的上手引导里登记（Agent 所在的机器也应该被管理）。
  install -m 640 -o "$SERVICE_USER" -g "$SERVICE_USER" "$SHARE_DIR/configs/inventory.default.json" "$INVENTORY"
  tz="$(timedatectl show -p Timezone --value 2>/dev/null || true)"
  [[ -z "$tz" && -f /etc/timezone ]] && tz="$(head -n1 /etc/timezone)"
  [[ -z "$tz" && -L /etc/localtime ]] && tz="$(readlink /etc/localtime | sed -E 's#.*/zoneinfo/##')"
  if [[ "$tz" =~ ^[A-Za-z_]+(/[A-Za-z0-9_+-]+)*$ ]]; then
    sed -i "s#\"timezone\": \"UTC\"#\"timezone\": \"$tz\"#" "$INVENTORY"
  fi
  if [[ "${LANG:-}" != zh* ]]; then
    sed -i -e 's#"name": "默认项目"#"name": "Default project"#' -e 's#"name": "默认环境"#"name": "Default environment"#' \
      -e 's#"description": "新装时[^"]*"#"description": "Register the machine the Agent runs on here first. Rename it later, or move the server to another environment."#' "$INVENTORY"
  fi
  echo "已建好资源登记 $INVENTORY（默认项目 / 默认环境，时区 ${tz:-UTC}），打开网页后按引导登记这台机器"
fi
# 资源登记必须归服务账号所有：被 root 运行的脚本改写过的话，Agent 会读不到而起不来。
chown "$SERVICE_USER:$SERVICE_USER" "$INVENTORY"
chmod 640 "$INVENTORY"

# 这台机器的网址：端口取 config.yaml 里的 listen（默认 18800），地址取本机的 IP（PUBLIC_URL 可以指定）。
PORT="$(grep -E '^ *listen:' "$CONFIG" | head -n1 | sed -E 's/.*:([0-9]+)".*/\1/')"
PORT="${PORT:-18800}"
# 跳过容器和虚拟化软件建的网卡（docker0、k3s 的 cni0 / flannel.1 等），别的机器连不到这些地址。
# 没有 ip 命令的精简系统退回用 hostname -I（分不出网卡）。规则和网页上引导列出本机地址时一样。
local_ips() {
  if command -v ip >/dev/null 2>&1; then
    ip -4 -o addr show scope global 2>/dev/null |
      awk '$2 !~ /^(docker|br-|veth|cni|podman|virbr|flannel|cali|vxlan|kube|lxc)/ { sub(/\/.*/, "", $4); print $4 }'
  else
    hostname -I 2>/dev/null | tr ' ' '\n'
  fi | grep -E '^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$' | grep -v '^127\.' | head -n 3 || true
}
mapfile -t LOCAL_IPS < <(local_ips)
FIRST_URL="${PUBLIC_URL:-http://${LOCAL_IPS[0]:-127.0.0.1}:$PORT}"
if $FRESH_CONFIG; then
  # 新装：通知里“打开故障页面”的链接用这台机器的真实网址（模板里写的是 127.0.0.1）。
  sed -i -E "s#^( *public_url: *)\"[^\"]*\"#\1\"$FIRST_URL\"#" "$CONFIG"
fi

step "3. 安装令牌"
touch "$ENV_FILE"
chown root:"$SERVICE_USER" "$ENV_FILE"
chmod 640 "$ENV_FILE"
if ! grep -q '^SIMPLEOPS_ACCESS_TOKEN=' "$ENV_FILE"; then
  echo "SIMPLEOPS_ACCESS_TOKEN=$(head -c 24 /dev/urandom | base64 | tr -d '/+=\n')" >> "$ENV_FILE"
  echo "已生成安装令牌（服务器上的脚本调用接口用），在 $ENV_FILE。"
fi

step "4. 数据库"
# 不问也不装：一般在网页上接；自动化部署可以用 SIMPLEOPS_DB_URL 传地址，见 setup-db.sh。
FRESH_CONFIG="$FRESH_CONFIG" bash "$SHARE_DIR/deploy/setup-db.sh"

# as_service 以服务账号的身份读取 simpleops.env 再运行命令，和服务实际运行时看到的环境一致。
# 用 runuser（util-linux 自带）而不是 sudo：最小化安装的系统可能没装 sudo。
as_service() {
  runuser -u "$SERVICE_USER" -- bash -c 'set -a; source "$1"; set +a; shift; exec "$@"' _ "$ENV_FILE" "$@"
}

# 已经接了数据库（升级，或者自动化部署传了地址）时，启动服务之前先连一次（库还没有时这一步会建好）：
# 版本、字符集、建表权限不达标就停在这里，说明原因，不启动服务、不打印“完成”。还没接时只提示，不算失败。
step "检查数据库"
if ! as_service "$BIN_DIR/simpleops-check" db -config "$CONFIG"; then
  cat >&2 <<MSG

数据库不满足要求，安装停在这里：程序和配置已经放好，服务没有启动（升级时旧版本服务照常运行）。
按上面 [失败] 那几行处理好后，重新执行 simpleops-agent-setup 即可（沿用已填的地址）。
要换地址：SIMPLEOPS_DB_URL='postgres://…' simpleops-agent-setup；或删掉 $CONF_DIR/credentials/db_url 后重新执行，装好后在网页上接。
MSG
  exit 1
fi

step "5. systemd 服务"
install -m 644 "$SHARE_DIR/deploy/simpleops-agent.service" /etc/systemd/system/simpleops-agent.service
systemctl daemon-reload
systemctl enable simpleops-agent >/dev/null 2>&1

step "预检（检查数据库和登记的资源能不能连上）"
as_service "$BIN_DIR/simpleops-check" -config "$CONFIG" -probe || true

# 没有模型 API Key 也启动：第一次打开网页的上手引导里接模型。
systemctl restart simpleops-agent
sleep 2
systemctl --no-pager --lines=5 status simpleops-agent || true

# 防火墙开着、端口没放行时，只打印放行的命令（不替管理员改防火墙）。
FIREWALL_TIP=""
if systemctl is-active --quiet firewalld 2>/dev/null && command -v firewall-cmd >/dev/null; then
  if ! firewall-cmd --query-port="$PORT/tcp" >/dev/null 2>&1; then
    FIREWALL_TIP="firewall-cmd --permanent --add-port=$PORT/tcp && firewall-cmd --reload"
  fi
elif command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q '^Status: active'; then
  if ! ufw status 2>/dev/null | grep -qE "^$PORT(/tcp)? +ALLOW"; then
    FIREWALL_TIP="ufw allow $PORT/tcp"
  fi
fi

echo
if $FRESH_CONFIG; then
  echo "完成。用浏览器打开（第一次打开会有上手引导，大约 10 分钟）："
else
  echo "完成（升级）。网页地址："
fi
if [[ -n "${PUBLIC_URL:-}" || ${#LOCAL_IPS[@]} -eq 0 ]]; then
  echo "  $FIRST_URL"
else
  for ip in "${LOCAL_IPS[@]}"; do echo "  http://$ip:$PORT"; done
fi
if [[ -n "$FIREWALL_TIP" ]]; then
  echo
  echo "这台机器开着防火墙，$PORT 端口还没放行，别的电脑打不开网页。需要的话由管理员运行："
  echo "  $FIREWALL_TIP"
fi

cat <<TIP

  用默认管理员登录：用户名 SimpleOps，密码 SimpleOps（只有它能新建和管理其他账号；新账号第一次登录要改密码）。
  第一次打开先“连接数据库”：填 PostgreSQL（15 以上）的地址、给 SimpleOps 的专属账号和密码，库 simpleops 由 Agent 自己建
  （账号没有建库权限时请 DBA 先建好）。还没有 PostgreSQL：先自己装一个，步骤见使用手册“安装、升级与备份”。
  数据库的备份和高可用由数据库那边负责（和一般的应用程序一样）。体检：simpleops-check db -config $CONFIG
  正式使用前先改默认管理员的密码：登录后点左下角头像 › 修改密码。还没接数据库时，知道默认密码的人都能打开“连接数据库”这一页，
  所以装好后尽快接好数据库、改密码。忘了密码：bash $SHARE_DIR/deploy/reset-root-password.sh（恢复成 SimpleOps）

把资源交给 Agent：网页上的上手引导（或“资源管理”）一步一步来——
  - 模型：在引导第 1 步或“设定 › 模型”里填 API Key；
  - 服务器：Agent 生成钥匙、只显示公钥，管理员在那台机器上用 root 运行页面给出的命令建只读账号
    （就是 $SHARE_DIR/deploy/add-readonly-account.sh），然后点“测试连接”；
  - Prometheus、日志、Grafana / CloudWatch 等的 MCP 接入：在“资源管理”里登记，账号由项目管理者建好只读的交给 Agent。
  - 知识库（可选）：装自家的知识库平台 SimpleOps Knowledge（另一个安装包，自己的网页和数据库，
    在 https://github.com/zed123-hub/simpleops-knowledge/releases 下载），
    在它的网页上发一个“运维”角色的接口令牌，再在 Agent“设定 › 知识库”填它的地址和令牌；
    或在“资源管理”里把已有的知识库（RAGFlow、Dify 等）登记成 MCP、勾“这是知识库”。
  网页上修改登记立即生效。配置在 $CONFIG，改完重启：systemctl restart simpleops-agent
  使用手册：$SHARE_DIR/docs/manual/zh/index.md（网页左下角头像菜单里也能打开）
TIP
