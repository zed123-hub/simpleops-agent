#!/usr/bin/env bash
# SimpleOps Knowledge（知识库平台）安装脚本：在 Linux 服务器上安装或升级（以 root 执行），可以重复执行，
# 已有的配置、令牌和数据不会被覆盖。知识库平台是可选的：不装它，SimpleOps Agent 也能完整使用。
#
#   tar 包：  tar xzf simpleops-knowledge-linux-amd64.tar.gz && cd simpleops-knowledge-linux-amd64 && sudo bash deploy/install.sh
#   rpm/deb： 包管理器已经把文件放好，运行 sudo simpleops-knowledge-setup（就是这个脚本）
#
# 装出来的位置：
#   /usr/bin/simpleops-knowledge                 程序（网页已经编在里面）
#   /usr/share/simpleops-knowledge               脚本（deploy/）、配置模板（configs/）
#   /etc/simpleops-knowledge                     配置 config.yaml、安装令牌 knowledge.env、数据库连接串 credentials/db_url
#   /var/lib/simpleops-knowledge                 数据：项目和库 libraries.json、网页上接的数据库地址（加密）
#
# 它做的事：
#   1. 创建运行服务的系统账号 simpleops-knowledge；
#   2. 放好程序和配置（已有的 config.yaml 不动）；
#   3. 生成安装令牌（只给服务器上的脚本用；网页用账号登录，根账号 SimpleOps / SimpleOps）；
#   4. 数据库：不碰。知识库平台和数据库是分开的，和一般的应用程序一样：装好后用浏览器打开网页，用默认管理员
#      SimpleOps / SimpleOps 登录，第一页“连接数据库”填 PostgreSQL（15 以上，装好 pgvector）的地址、专属账号、密码，
#      库 simpleops_knowledge 由程序自己建。单机试用也一样，PostgreSQL 由你们自己装（见使用手册）；
#   5. 安装 systemd 服务 simpleops-knowledge 并启动（端口 18900；没接数据库也启动）；
#   6. 第一次安装时已经接了数据库（用环境变量传了地址）、这台机器上装了 SimpleOps Agent 且它还没接知识库时，
#      自动建一个“运维”令牌把 Agent 接上（SIMPLEOPS_KNOWLEDGE_CONNECT_AGENT=no 不接）。
#
# 自动化部署（Ansible 等）想跳过网页上接数据库那一步时，用环境变量传地址：
#   SIMPLEOPS_KNOWLEDGE_DB_URL='postgres://账号:密码@db.example.com:5432/simpleops_knowledge?sslmode=require' simpleops-knowledge-setup
#   PUBLIC_URL=https://kb.example.com  浏览器打开知识库平台的地址（默认 http://本机IP:18900）
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN_DIR="/usr/bin"
SHARE_DIR="/usr/share/simpleops-knowledge"
CONF_DIR="/etc/simpleops-knowledge"
DATA_DIR="/var/lib/simpleops-knowledge"
CONFIG="$CONF_DIR/config.yaml"
ENV_FILE="$CONF_DIR/knowledge.env"
DB_URL_FILE="$CONF_DIR/credentials/db_url"
SERVICE_USER="simpleops-knowledge"
AGENT_CONFIG="/etc/simpleops-agent/config.yaml"

step() { echo; echo "==> $*"; }
say() { echo "    $*"; }
die() { echo; echo "安装停在这里：$*" >&2; exit 1; }

[[ $EUID -eq 0 ]] || die "请用 root 执行"

step "1. 系统账号 $SERVICE_USER"
if ! id "$SERVICE_USER" >/dev/null 2>&1; then
  useradd --system --no-create-home --shell /sbin/nologin --comment "SimpleOps Knowledge service" "$SERVICE_USER"
fi

step "2. 程序和配置"
if [[ "$SCRIPT_DIR" == "$SHARE_DIR/deploy" ]]; then
  # rpm/deb：包管理器已经放好了。
  [[ -x "$BIN_DIR/simpleops-knowledge" ]] || die "没找到 $BIN_DIR/simpleops-knowledge，请重新安装 simpleops-knowledge 这个包"
else
  # tar 包：程序在包的最上层（deploy/ 的上一级）；源码里 make build 编出来的在 bin/。
  PACKAGE_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
  BIN_SRC=""
  for dir in "$PACKAGE_DIR" "$PACKAGE_DIR/bin" "$PACKAGE_DIR/../bin"; do
    [[ -x "$dir/simpleops-knowledge" ]] && { BIN_SRC="$dir"; break; }
  done
  [[ -n "$BIN_SRC" ]] || die "没找到 simpleops-knowledge，请在解压后的安装包目录里执行 bash deploy/install.sh"
  CONF_SRC=""
  for dir in "$PACKAGE_DIR/configs" "$PACKAGE_DIR/../configs"; do
    [[ -f "$dir/knowledge.default.yaml" ]] && { CONF_SRC="$dir"; break; }
  done
  [[ -n "$CONF_SRC" ]] || die "没找到配置模板 configs/knowledge.default.yaml"
  install -m 755 "$BIN_SRC/simpleops-knowledge" "$BIN_DIR/"
  install -d -m 755 "$SHARE_DIR" "$SHARE_DIR/configs"
  rm -rf "$SHARE_DIR/deploy"
  cp -r "$SCRIPT_DIR" "$SHARE_DIR/deploy"
  install -m 644 "$CONF_SRC/knowledge.default.yaml" "$SHARE_DIR/configs/"
  for f in LICENSE NOTICE THIRD_PARTY_LICENSES; do
    for dir in "$PACKAGE_DIR" "$PACKAGE_DIR/.."; do
      [[ -f "$dir/$f" ]] && { install -m 644 "$dir/$f" "$SHARE_DIR/"; break; }
    done
  done
  chown -R root:root "$SHARE_DIR"
  chmod -R u=rwX,go=rX "$SHARE_DIR"
  install -m 755 "$SCRIPT_DIR/simpleops-knowledge-setup" "$BIN_DIR/simpleops-knowledge-setup"
  say "程序已放到 $BIN_DIR，脚本在 $SHARE_DIR"
fi

install -d -m 750 -o root -g "$SERVICE_USER" "$CONF_DIR" "$CONF_DIR/credentials"
FRESH_CONFIG=false
if [[ -f "$CONFIG" ]]; then
  say "保留已有的 $CONFIG（新版本的模板在 $SHARE_DIR/configs/knowledge.default.yaml）"
else
  install -m 640 -o root -g "$SERVICE_USER" "$SHARE_DIR/configs/knowledge.default.yaml" "$CONFIG"
  FRESH_CONFIG=true
fi
install -d -m 750 -o "$SERVICE_USER" -g "$SERVICE_USER" "$DATA_DIR"

PORT="$(grep -E '^ *listen:' "$CONFIG" | head -n1 | sed -E 's/.*:([0-9]+)".*/\1/')"
PORT="${PORT:-18900}"
local_ip() {
  if command -v ip >/dev/null 2>&1; then
    ip -4 -o addr show scope global 2>/dev/null |
      awk '$2 !~ /^(docker|br-|veth|cni|podman|virbr|flannel|cali|vxlan|kube|lxc)/ { sub(/\/.*/, "", $4); print $4 }'
  else
    hostname -I 2>/dev/null | tr ' ' '\n'
  fi | grep -E '^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$' | grep -v '^127\.' | head -n 1 || true
}
FIRST_URL="${PUBLIC_URL:-http://$(local_ip | head -n1):$PORT}"
[[ "$FIRST_URL" == "http://:$PORT" ]] && FIRST_URL="http://127.0.0.1:$PORT"
if $FRESH_CONFIG; then
  sed -i -E "s#^( *public_url: *)\"[^\"]*\"#\1\"$FIRST_URL\"#" "$CONFIG"
fi

step "3. 安装令牌"
touch "$ENV_FILE"
chown root:"$SERVICE_USER" "$ENV_FILE"
chmod 640 "$ENV_FILE"
if ! grep -q '^SIMPLEOPS_KNOWLEDGE_TOKEN=' "$ENV_FILE"; then
  echo "SIMPLEOPS_KNOWLEDGE_TOKEN=$(head -c 24 /dev/urandom | base64 | tr -d '/+=\n')" >> "$ENV_FILE"
  say "已生成安装令牌（服务器上的脚本调用接口用），在 $ENV_FILE"
fi
INSTALL_TOKEN="$(grep '^SIMPLEOPS_KNOWLEDGE_TOKEN=' "$ENV_FILE" | head -n1 | cut -d= -f2-)"

step "4. 数据库"
write_db_url() {
  (umask 027; printf '%s\n' "$1" > "$DB_URL_FILE.tmp")
  chown root:"$SERVICE_USER" "$DB_URL_FILE.tmp"
  chmod 640 "$DB_URL_FILE.tmp"
  mv "$DB_URL_FILE.tmp" "$DB_URL_FILE"
}
# 配置里的 database 段只写地址引用（早期测试版的 builtin 写法和 backup_dir 一并改掉）。
sed -i -E "/^database:/,/^[^ \t#]/ { s#^( *mode: *)\"[^\"]*\"#\1\"external\"#; /^ *backup_dir:/d }" "$CONFIG"
# 不问也不装：一般在网页上接；有 SIMPLEOPS_KNOWLEDGE_DB_URL 时写进 db_url（文件不存在 = 还没接）。
url="$(printf '%s' "${SIMPLEOPS_KNOWLEDGE_DB_URL:-}" | tr -d '\r\n')"
if [[ -n "$url" ]]; then
  [[ "$url" =~ ^postgres(ql)?:// || "$url" == *"host="* ]] || die "SIMPLEOPS_KNOWLEDGE_DB_URL 格式不对，应该以 postgres:// 开头"
  install -d -m 750 -o root -g "$SERVICE_USER" "$CONF_DIR/credentials"
  write_db_url "$url"
  say "数据库地址已写入 $DB_URL_FILE（权限 640，屏幕上不显示）"
elif [[ -s "$DATA_DIR/database.json" ]]; then
  say "沿用网页上接的数据库地址（加密存在 $DATA_DIR/database.json）"
elif [[ -s "$DB_URL_FILE" ]]; then
  say "沿用已有的数据库地址 $DB_URL_FILE"
else
  say "还没有接数据库：装好后用浏览器打开网页，用默认管理员登录，第一页填数据库地址"
fi

step "5. systemd 服务"
install -m 644 "$SHARE_DIR/deploy/simpleops-knowledge.service" /etc/systemd/system/simpleops-knowledge.service
systemctl daemon-reload
systemctl enable simpleops-knowledge >/dev/null 2>&1
systemctl restart simpleops-knowledge
ok=false
# 第一次启动要建库、建表，数据库在别的机器上时也要多等一会儿。
for _ in $(seq 1 90); do
  if curl -fsS "http://127.0.0.1:$PORT/healthz" 2>/dev/null | grep -q simpleops-knowledge; then ok=true; break; fi
  sleep 1
done
if ! $ok; then
  systemctl --no-pager --lines=20 status simpleops-knowledge || true
  die "服务 90 秒内没有起来，原因见上面的日志（journalctl -u simpleops-knowledge -n 50）；
  数据库连不上或账号权限不够时，改好后重新执行 simpleops-knowledge-setup（换地址：SIMPLEOPS_KNOWLEDGE_DB_URL='postgres://…' simpleops-knowledge-setup）"
fi
# 还没接数据库时健康检查会带 "setup":true（只有网页上的“连接数据库”那一页能用）。
SETUP_MODE=false
curl -fsS "http://127.0.0.1:$PORT/healthz" 2>/dev/null | grep -q '"setup":true' && SETUP_MODE=true
say "服务已启动：systemctl status simpleops-knowledge"

# 第一次安装、本机装了 SimpleOps Agent、它的配置里还没有 knowledge 段时：建一个“运维”令牌，把 Agent 接到这个知识库平台。
# 升级时不动 Agent（Agent 可能已经在网页“设定 › 知识库”里接好了，那份设置存在 Agent 的数据库里，这里看不到）。
AGENT_TIP=""
if $FRESH_CONFIG && [[ -f "$AGENT_CONFIG" && "${SIMPLEOPS_KNOWLEDGE_CONNECT_AGENT:-yes}" != "no" ]]; then
  if $SETUP_MODE; then
    AGENT_TIP="本机装了 SimpleOps Agent：知识库平台接好数据库后，在它的网页“设定 › 接口令牌”发一个“运维”令牌，
再到 Agent 网页“设定 › 知识库”填地址 http://127.0.0.1:$PORT 和这个令牌。"
  elif grep -qE '^knowledge:' "$AGENT_CONFIG"; then
    AGENT_TIP="本机 SimpleOps Agent 的配置里已经有 knowledge 段，没有改动。"
  else
    step "6. 接上本机的 SimpleOps Agent"
    resp="$(curl -fsS -X POST "http://127.0.0.1:$PORT/api/v1/tokens" -H "Authorization: Bearer $INSTALL_TOKEN" \
      -H 'Content-Type: application/json' -H 'X-Operator: simpleops-knowledge-setup' \
      -d "{\"name\":\"simpleops-agent@$(hostname -s 2>/dev/null || echo local)\",\"role\":\"operator\"}" 2>/dev/null || true)"
    token="$(printf '%s' "$resp" | grep -o '"raw":"sok_[^"]*"' | head -n1 | cut -d'"' -f4)"
    if [[ -z "$token" ]]; then
      AGENT_TIP="没能自动接上本机的 Agent（建令牌失败），请在 Agent 网页“设定 › 知识库”里手动接。"
    else
      AGENT_TOKEN_FILE="/etc/simpleops-agent/credentials/knowledge_token"
      (umask 027; printf '%s\n' "$token" > "$AGENT_TOKEN_FILE")
      chown root:simpleops-agent "$AGENT_TOKEN_FILE" 2>/dev/null || true
      chmod 640 "$AGENT_TOKEN_FILE"
      cp -p "$AGENT_CONFIG" "$AGENT_CONFIG.bak-knowledge-$(date +%Y%m%d%H%M%S)"
      cat >> "$AGENT_CONFIG" <<YAML

# 自家知识库平台 SimpleOps Knowledge（由 simpleops-knowledge-setup 自动加上；网页“设定 › 知识库”保存过以后以网页为准）
knowledge:
  url: "http://127.0.0.1:$PORT"
  token_ref: "file:$AGENT_TOKEN_FILE"
YAML
      systemctl restart simpleops-agent 2>/dev/null || true
      AGENT_TIP="已把本机的 SimpleOps Agent 接到这个知识库平台（令牌在 $AGENT_TOKEN_FILE，Agent 已重启）。"
    fi
  fi
fi

FIREWALL_TIP=""
if systemctl is-active --quiet firewalld 2>/dev/null && command -v firewall-cmd >/dev/null; then
  firewall-cmd --query-port="$PORT/tcp" >/dev/null 2>&1 || FIREWALL_TIP="firewall-cmd --permanent --add-port=$PORT/tcp && firewall-cmd --reload"
elif command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q '^Status: active'; then
  ufw status 2>/dev/null | grep -qE "^$PORT(/tcp)? +ALLOW" || FIREWALL_TIP="ufw allow $PORT/tcp"
fi

PUBLIC="$(grep -E '^ *public_url:' "$CONFIG" | head -n1 | sed -E 's/.*"([^"]*)".*/\1/')"
echo
if $FRESH_CONFIG; then echo "完成。用浏览器打开知识库平台："; else echo "完成（升级）。网页地址："; fi
echo "  ${PUBLIC:-$FIRST_URL}"
[[ -n "$AGENT_TIP" ]] && { echo; echo "$AGENT_TIP"; }
if [[ -n "$FIREWALL_TIP" ]]; then
  echo
  echo "这台机器开着防火墙，$PORT 端口还没放行，别的电脑打不开网页。需要的话由管理员运行："
  echo "  $FIREWALL_TIP"
fi
cat <<TIP

  用默认管理员登录：用户名 SimpleOps，密码 SimpleOps（知识库平台的账号和 Agent 的账号是分开的）。
  第一次打开先“连接数据库”：填 PostgreSQL（15 以上，装好 pgvector）的地址、给知识库平台的专属账号和密码，
  库 simpleops_knowledge 由程序自己建（账号没有建库权限时请 DBA 先建好；pgvector 要由超级用户启用一次）。
  还没有 PostgreSQL：先自己装一个，步骤见使用手册“安装、升级与备份”。数据库的备份由数据库那边负责。
  正式使用前先改默认管理员的密码。还没接数据库时，知道默认密码的人都能打开“连接数据库”这一页，所以装好后尽快接好。
  忘了密码：bash $SHARE_DIR/deploy/reset-root-password.sh

  接下来：
  - 设定 › 模型：配向量模型（按意思检索）、重排模型和图片理解模型（都可选，不配也能按关键词查）；
  - 项目和库：每个项目一个通用库、每个环境一个环境库。Agent 用哪个项目、每个环境查哪个库在 Agent 里选，默认按同 ID 对上（新装时两边都是 default）；
  - 设定 › 接口令牌：给别的机器上的 SimpleOps Agent、别的 Agent 或工具用（MCP 地址 ${PUBLIC:-$FIRST_URL}/mcp）。
  配置在 $CONFIG，改完重启：systemctl restart simpleops-knowledge
TIP
