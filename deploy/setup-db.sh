#!/usr/bin/env bash
# 数据库设置（install.sh 在安装、升级时调用；以 root 执行）。
#
# 数据库有两种（安装时选一次，以后再执行 install.sh 不会再问）：
#   内置（builtin）：在本机用容器跑 PostgreSQL + pgvector，只监听 127.0.0.1:15432，每天 03:30 自动备份。
#   外部（external）：用你们已有的 PostgreSQL（15 以上，装好 pgvector），填连接串；高可用和备份由你们负责。
#
# 不想交互时用环境变量指定：
#   SIMPLEOPS_DB_MODE=builtin simpleops-agent-setup
#   SIMPLEOPS_DB_MODE=external SIMPLEOPS_DB_URL='postgres://simpleops:密码@db.example.com:5432/simpleops?sslmode=require' simpleops-agent-setup
#   SIMPLEOPS_PG_IMAGE=...   内置数据库换镜像（只在第一次安装时生效；装好以后换大版本要先备份再恢复，见手册“安装、升级与备份”）
#
# 连接串只写在 /etc/simpleops-agent/credentials/db_url（root 可写，simpleops-agent 可读），配置文件里只写引用。
set -euo pipefail

SHARE_DIR="/usr/share/simpleops-agent"
CONF_DIR="/etc/simpleops-agent"
DATA_DIR="/var/lib/simpleops-agent"
SERVICE_USER="simpleops-agent"
FRESH_CONFIG="${FRESH_CONFIG:-false}"   # install.sh 这次是不是新放的 config.yaml（新装）

CONFIG="$CONF_DIR/config.yaml"
DB_URL_FILE="$CONF_DIR/credentials/db_url"
PG_ENV="$CONF_DIR/postgres.env"
PG_DATA="/var/lib/simpleops-postgres"
PG_PORT=15432
BACKUP_DIR="$DATA_DIR/backups"
DEFAULT_IMAGE="pgvector/pgvector:0.8.7-pg18"

say() { echo "    $*"; }
die() { echo; echo "数据库设置失败：$*" >&2; exit 1; }

# db_block 打印 config.yaml 里 database: 段的内容（不含 database: 这一行）。
db_block() { awk '/^database:/{f=1;next} f&&/^[^ \t]/{f=0} f' "$CONFIG"; }
# db_value KEY 读 database 段里某一项的值（去掉引号和行尾注释），没有这一项时输出空。
db_value() {
  { db_block | grep -E "^[[:space:]]+$1:" || true; } | head -n1 |
    sed -E "s/^[[:space:]]+$1:[[:space:]]*//; s/[[:space:]]+#.*$//; s/^\"(.*)\"$/\1/; s/^'(.*)'$/\1/"
}

# write_db_block MODE 把 config.yaml 的 database 段换成新写法（改之前备份一份）。
write_db_block() {
  local mode="$1" backup_line=""
  [[ "$mode" == "builtin" ]] && backup_line="  backup_dir: \"$BACKUP_DIR\"   # 每日备份放这里（backup-db.sh 写入，页面读取）"
  local block
  block="$(cat <<YAML
database:
  # builtin：本机内置的 PostgreSQL（容器 simpleops-postgres）；external：你们已有的 PostgreSQL。
  mode: "$mode"
  # 连接串放在只有 root 能改的文件里，这里只写引用。
  url_ref: "file:$DB_URL_FILE"
$backup_line
YAML
)"
  cp -p "$CONFIG" "$CONFIG.bak-db-$(date +%Y%m%d%H%M%S)"
  if grep -q '^database:' "$CONFIG"; then
    # 把 database: 到下一个顶格的行之间整段替换掉。
    BLOCK="$block" awk '
      /^database:/ { print ENVIRON["BLOCK"]; print ""; skip = 1; next }
      skip && /^[^ \t]/ { skip = 0 }
      skip { next }
      { print }
    ' "$CONFIG" > "$CONFIG.tmp"
  else
    { cat "$CONFIG"; echo; echo "$block"; } > "$CONFIG.tmp"
  fi
  # 去掉替换后可能留下的连续空行。
  cat -s "$CONFIG.tmp" > "$CONFIG" && rm -f "$CONFIG.tmp"
  chown root:"$SERVICE_USER" "$CONFIG"
  chmod 640 "$CONFIG"
  say "config.yaml 的 database 段已改为 $mode 模式（改之前的备份：$CONFIG.bak-db-*）"
}

# write_db_url URL 写连接串文件（不在屏幕上显示）。
write_db_url() {
  install -d -m 750 -o root -g "$SERVICE_USER" "$CONF_DIR/credentials"
  (umask 027; printf '%s\n' "$1" > "$DB_URL_FILE.tmp")
  chown root:"$SERVICE_USER" "$DB_URL_FILE.tmp"
  chmod 640 "$DB_URL_FILE.tmp"
  mv "$DB_URL_FILE.tmp" "$DB_URL_FILE"
}

# choose_mode 决定用哪种数据库：环境变量 → 交互询问 → 默认内置。
choose_mode() {
  local mode="${SIMPLEOPS_DB_MODE:-}"
  if [[ -z "$mode" && -t 0 ]]; then
    # 提示写到标准错误：这个函数的标准输出是返回值（被 $(...) 接收）。
    {
      echo
      echo "数据库用哪一种？"
      echo "  1) 内置（推荐给单机和演示）：在本机用容器跑一个 PostgreSQL，每天自动备份"
      echo "  2) 外部：用你们已有的 PostgreSQL，填连接串（高可用和备份由你们负责）"
    } >&2
    local answer
    read -r -p "请输入 1 或 2 [1]：" answer
    case "${answer:-1}" in
      1) mode="builtin" ;;
      2) mode="external" ;;
      *) die "只能输入 1 或 2" ;;
    esac
  fi
  mode="${mode:-builtin}"
  [[ "$mode" == "builtin" || "$mode" == "external" ]] || die "SIMPLEOPS_DB_MODE 只能是 builtin 或 external，当前是 $mode"
  echo "$mode"
}

# setup_external 外部数据库：读连接串，写进 db_url。
setup_external() {
  local url="${SIMPLEOPS_DB_URL:-}"
  if [[ -z "$url" && -f "$DB_URL_FILE" ]]; then
    say "沿用已有的连接串 $DB_URL_FILE"
    return
  fi
  if [[ -z "$url" && -t 0 ]]; then
    cat <<'TIP'

    请数据库管理员先准备好库和账号（PostgreSQL 15 以上，需要 pgvector 扩展），例如：
      CREATE USER simpleops WITH PASSWORD '……';
      CREATE DATABASE simpleops OWNER simpleops ENCODING 'UTF8' TEMPLATE template0;
      \c simpleops
      CREATE EXTENSION IF NOT EXISTS vector;
      GRANT CREATE, USAGE ON SCHEMA public TO simpleops;
TIP
    read -r -s -p "请输入连接串（输入时不显示），例如 postgres://simpleops:密码@db.example.com:5432/simpleops?sslmode=require：" url
    echo
  fi
  url="$(printf '%s' "$url" | tr -d '\r\n')"
  [[ -n "$url" ]] || die "外部数据库需要连接串：用环境变量 SIMPLEOPS_DB_URL 传入，或在终端里执行 simpleops-agent-setup 按提示输入"
  [[ "$url" =~ ^postgres(ql)?:// || "$url" == *"host="* ]] || die "连接串格式不对，应该以 postgres:// 开头"
  write_db_url "$url"
  say "连接串已写入 $DB_URL_FILE（权限 640，屏幕上不显示）"
}

# setup_builtin 内置数据库：容器、systemd 服务、每日备份。
setup_builtin() {
  local cli
  cli="$(command -v docker || command -v podman || true)"
  if [[ -z "$cli" ]]; then
    die "内置数据库需要 Docker 或 Podman，这台机器上没有。两种办法：
  1) 安装 Docker（装法见 https://docs.docker.com/engine/install/ ，装好后 systemctl enable --now docker），然后重新执行 simpleops-agent-setup；
  2) 自己装好 PostgreSQL 15+ 和 pgvector，然后用外部模式：SIMPLEOPS_DB_MODE=external simpleops-agent-setup"
  fi
  "$cli" info >/dev/null 2>&1 || die "$cli 装了但用不了（服务没启动？）。请先执行：systemctl enable --now $(basename "$cli")"

  # 账号密码第一次随机生成，之后一直沿用（数据库里存的就是这个密码）。镜像版本也固定下来，
  # 以后升级 Agent 不会自动换 PostgreSQL 大版本（换大版本要备份恢复）。
  if [[ ! -f "$PG_ENV" ]]; then
    (umask 077; cat > "$PG_ENV" <<ENV
# 内置数据库的账号和镜像（第一次安装时生成；数据库里存的就是这个密码，不能只改这里）
POSTGRES_USER=simpleops
POSTGRES_DB=simpleops
POSTGRES_PASSWORD=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
SIMPLEOPS_PG_IMAGE=${SIMPLEOPS_PG_IMAGE:-$DEFAULT_IMAGE}
SIMPLEOPS_CONTAINER_CLI=$cli
ENV
)
    say "已生成内置数据库的账号密码（$PG_ENV，只有 root 能读）"
  fi
  chown root:root "$PG_ENV"
  chmod 600 "$PG_ENV"
  # shellcheck disable=SC1090
  source "$PG_ENV"
  write_db_url "postgres://$POSTGRES_USER:$POSTGRES_PASSWORD@127.0.0.1:$PG_PORT/$POSTGRES_DB?sslmode=disable"

  if ! "$cli" image inspect "$SIMPLEOPS_PG_IMAGE" >/dev/null 2>&1; then
    say "下载数据库镜像 $SIMPLEOPS_PG_IMAGE（第一次需要几分钟）"
    "$cli" pull "$SIMPLEOPS_PG_IMAGE" || die "下载镜像失败。请检查这台机器能不能访问 Docker Hub；访问不了时，用 Releases 里的离线镜像包（simpleops-postgres-image-linux-<架构>.tar.gz，$cli load -i 导入）、配置镜像加速，或用 SIMPLEOPS_PG_IMAGE 换一个镜像地址，见手册“安装、升级与备份 › 网络受限时安装”，然后重新执行 simpleops-agent-setup"
  fi
  # 挂载点要让容器里的 postgres 用户（uid 999）能进去：镜像自己的 /var/lib/postgresql 是 1777，
  # 绑定挂载会用宿主机目录的权限盖掉它。目录本身不放数据，真正的数据目录（18/docker）由镜像建成
  # postgres 所有、权限 700，所以这里 755 就够了。
  install -d -m 755 "$PG_DATA"

  local unit=/etc/systemd/system/simpleops-postgres.service
  sed "s#@CLI@#$cli#g" "$SHARE_DIR/deploy/simpleops-postgres.service" > "$unit.new"
  local changed=true
  if [[ -f "$unit" ]] && cmp -s "$unit" "$unit.new"; then changed=false; fi
  mv "$unit.new" "$unit"
  chmod 644 "$unit"
  install -m 644 "$SHARE_DIR/deploy/simpleops-db-backup.service" "$SHARE_DIR/deploy/simpleops-db-backup.timer" /etc/systemd/system/
  systemctl daemon-reload
  systemctl enable simpleops-postgres simpleops-db-backup.timer >/dev/null 2>&1
  if $changed || ! systemctl is-active --quiet simpleops-postgres; then
    systemctl restart simpleops-postgres
  fi
  systemctl start simpleops-db-backup.timer
  install -d -m 750 -o root -g "$SERVICE_USER" "$BACKUP_DIR"

  # 等数据库能用（第一次启动要初始化，十几秒）。用 TCP 检查：初始化期间只开本地套接字，避免误判。
  say "等待内置数据库就绪……"
  local i
  for i in $(seq 1 90); do
    if "$cli" exec simpleops-postgres pg_isready -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" >/dev/null 2>&1; then
      say "内置数据库已就绪：127.0.0.1:$PG_PORT（systemctl status simpleops-postgres）"
      return
    fi
    sleep 2
  done
  die "内置数据库 3 分钟内没有就绪。查看原因：journalctl -u simpleops-postgres -n 50"
}

# ---------- 主流程 ----------
[[ $EUID -eq 0 ]] || die "请用 root 执行"
[[ -f "$CONFIG" ]] || die "没有 $CONFIG"

url_ref="$(db_value url_ref)"
mode="$(db_value mode)"

if [[ "$FRESH_CONFIG" == "true" || -z "$url_ref" ]]; then
  # 新装：问一次用哪种。
  mode="$(choose_mode)"
  write_db_block "$mode"
else
  # 以前装过：沿用安装时的选择，不再问。
  mode="${mode:-external}"
  say "沿用已有的数据库设置：$mode 模式"
fi

case "$mode" in
  builtin) setup_builtin ;;
  external) setup_external ;;
  *) die "database.mode 只能是 builtin 或 external，当前是 $mode" ;;
esac
