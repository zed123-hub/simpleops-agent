#!/usr/bin/env bash
# 数据库设置（install.sh 在安装、升级时调用；以 root 执行）。
#
# Agent 和数据库是分开的，和一般的应用程序一样：安装时不碰数据库，Agent 装好就能启动，处在“还没接数据库”的状态。
# 用浏览器打开网页，用默认管理员 SimpleOps / SimpleOps 登录，第一页就是“连接数据库”：填 PostgreSQL（15 以上）
# 服务的地址、专属账号、密码，测试连接，保存。库 simpleops 由 Agent 自己建（账号没有建库权限时请 DBA 先建好）。
# 单机试用也一样：先自己装好 PostgreSQL（见使用手册“安装、升级与备份”），再在网页上填地址。
#
# 这个脚本只做两件事：
#   1. config.yaml 的 database 段写成“地址在 /etc/simpleops-agent/credentials/db_url”（文件不存在 = 还没接，网页上接）；
#   2. 自动化部署（Ansible 等）想跳过网页那一步时，用环境变量把地址传进来，写进那个文件：
#        SIMPLEOPS_DB_URL='postgres://账号:密码@db.example.com:5432/simpleops?sslmode=require' simpleops-agent-setup
#      不传就什么都不问。
#
# 网页上接的地址加密存在 /var/lib/simpleops-agent/database.json，优先于这里的文件。
set -euo pipefail

SHARE_DIR="/usr/share/simpleops-agent"
CONF_DIR="/etc/simpleops-agent"
DATA_DIR="/var/lib/simpleops-agent"
SERVICE_USER="simpleops-agent"
FRESH_CONFIG="${FRESH_CONFIG:-false}"   # install.sh 这次是不是新放的 config.yaml（新装）

CONFIG="$CONF_DIR/config.yaml"
DB_URL_FILE="$CONF_DIR/credentials/db_url"

say() { echo "    $*"; }
die() { echo; echo "数据库设置失败：$*" >&2; exit 1; }

# db_block 打印 config.yaml 里 database: 段的内容（不含 database: 这一行）。
db_block() { awk '/^database:/{f=1;next} f&&/^[^ \t]/{f=0} f' "$CONFIG"; }
# db_value KEY 读 database 段里某一项的值（去掉引号和行尾注释），没有这一项时输出空。
db_value() {
  { db_block | grep -E "^[[:space:]]+$1:" || true; } | head -n1 |
    sed -E "s/^[[:space:]]+$1:[[:space:]]*//; s/[[:space:]]+#.*$//; s/^\"(.*)\"$/\1/; s/^'(.*)'$/\1/"
}

# write_db_block 把 config.yaml 的 database 段换成新写法（改之前备份一份）。
write_db_block() {
  local mode="external" block
  block="$(cat <<YAML
database:
  # Agent 和数据库分开：一般在网页上接（第一页“连接数据库”，地址加密存在数据目录里）。
  # 自动化部署可以把地址写进下面这个文件（只有 root 能改）跳过网页那一步；文件不存在 = 还没接。
  mode: "$mode"
  url_ref: "file:$DB_URL_FILE"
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
  say "config.yaml 的 database 段已写好（改之前的备份：$CONFIG.bak-db-*）"
}

# write_db_url URL 写连接串文件（不在屏幕上显示）。
write_db_url() {
  install -d -m 750 -o root -g "$SERVICE_USER" "$CONF_DIR/credentials"
  (umask 027; printf '%s\n' "$1" > "$DB_URL_FILE.tmp")
  chown root:"$SERVICE_USER" "$DB_URL_FILE.tmp"
  chmod 640 "$DB_URL_FILE.tmp"
  mv "$DB_URL_FILE.tmp" "$DB_URL_FILE"
}

# setup_url 有 SIMPLEOPS_DB_URL 时写进 db_url；没有就不问（装好后在网页上接）。
setup_url() {
  local url="${SIMPLEOPS_DB_URL:-}"
  url="$(printf '%s' "$url" | tr -d '\r\n')"
  if [[ -z "$url" ]]; then
    if [[ -s "$DATA_DIR/database.json" ]]; then
      say "沿用网页上接的数据库地址（加密存在 $DATA_DIR/database.json）"
    elif [[ -s "$DB_URL_FILE" ]]; then
      say "沿用已有的数据库地址 $DB_URL_FILE"
    else
      say "还没有接数据库：装好后用浏览器打开网页，用默认管理员登录，第一页填数据库地址"
    fi
    return
  fi
  [[ "$url" =~ ^postgres(ql)?:// || "$url" == *"host="* ]] || die "SIMPLEOPS_DB_URL 格式不对，应该以 postgres:// 开头"
  write_db_url "$url"
  say "数据库地址已写入 $DB_URL_FILE（权限 640，屏幕上不显示）"
}

# ---------- 主流程 ----------
[[ $EUID -eq 0 ]] || die "请用 root 执行"
[[ -f "$CONFIG" ]] || die "没有 $CONFIG"

url_ref="$(db_value url_ref)"
mode="$(db_value mode)"
if [[ ( -z "$url_ref" && -z "$(db_value url)" ) || "$mode" == "builtin" ]]; then
  # 新装（或者是早期测试版留下的 builtin 写法）：写成“地址在文件里”的 database 段。
  write_db_block
fi
setup_url
