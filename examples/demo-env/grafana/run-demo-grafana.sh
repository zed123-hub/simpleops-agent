#!/usr/bin/env bash
# 启动演示环境的 Grafana（扮演“项目自己的 Grafana”，不属于 SimpleOps Agent）。
#
#   - 容器名 demo-grafana，宿主机网络，端口 3000（可用 PORT=xxxx 覆盖）；
#   - 匿名用户是 Viewer，并允许使用 Explore（证据里的图表链接打开 Explore）；
#   - 允许被别的页面内嵌显示（Agent 网页右侧的内置浏览器面板）；
#   - 管理员密码随机生成，只保存在 /opt/demo-env/grafana/admin_password（600），不显示。
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PORT="${PORT:-3000}"
IMAGE="${IMAGE:-grafana/grafana:12.4.16}"
STATE_DIR="/opt/demo-env/grafana"
# 浏览器访问 Grafana 的地址：默认本机第一个 IP，可用 PUBLIC_URL 指定
PUBLIC_URL="${PUBLIC_URL:-http://$(hostname -I 2>/dev/null | awk '{print $1}'):${PORT}/}"

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi
if docker ps -a --format '{{.Names}}' | grep -qx demo-grafana; then
  echo "容器 demo-grafana 已存在，跳过创建。需要重建时先执行：docker rm -f demo-grafana"
  exit 0
fi
if ss -ltn | awk '{print $4}' | grep -qE "[:.]${PORT}\$"; then
  echo "端口 ${PORT} 已被占用，请用 PORT=其它端口 重新执行" >&2
  exit 1
fi

install -d -m 755 "$STATE_DIR"
install -d -m 755 "$STATE_DIR/provisioning"
cp -r "$HERE/provisioning/." "$STATE_DIR/provisioning/"
if [[ ! -f "$STATE_DIR/admin_password" ]]; then
  head -c 18 /dev/urandom | base64 | tr -d '/+=\n' > "$STATE_DIR/admin_password"
fi
chown 472:472 "$STATE_DIR/admin_password"   # 472 是 Grafana 容器里的用户
chmod 600 "$STATE_DIR/admin_password"

docker run -d --name demo-grafana --restart unless-stopped --network host --memory 256m \
  -e GF_SERVER_HTTP_PORT="$PORT" \
  -e GF_SERVER_ROOT_URL="$PUBLIC_URL" \
  -e GF_SECURITY_ADMIN_PASSWORD__FILE=/run/secrets/admin_password \
  -e GF_SECURITY_ALLOW_EMBEDDING=true \
  -e GF_AUTH_ANONYMOUS_ENABLED=true \
  -e GF_AUTH_ANONYMOUS_ORG_ROLE=Viewer \
  -e GF_USERS_VIEWERS_CAN_EDIT=true \
  -e GF_USERS_ALLOW_SIGN_UP=false \
  -e GF_ANALYTICS_REPORTING_ENABLED=false \
  -e GF_ANALYTICS_CHECK_FOR_UPDATES=false \
  -e GF_NEWS_NEWS_FEED_ENABLED=false \
  -v "$STATE_DIR/admin_password:/run/secrets/admin_password:ro,z" \
  -v "$STATE_DIR/provisioning:/etc/grafana/provisioning:ro,z" \
  -v demo-grafana-data:/var/lib/grafana \
  "$IMAGE" >/dev/null

echo -n "等待 Grafana 启动"
for _ in $(seq 1 60); do
  if curl -fsS "http://127.0.0.1:${PORT}/api/health" >/dev/null 2>&1; then echo " 完成"; break; fi
  echo -n "."; sleep 2
done
curl -fsS "http://127.0.0.1:${PORT}/api/health"; echo
echo "演示 Grafana：${PUBLIC_URL}（匿名只读）。管理员密码在 $STATE_DIR/admin_password"
