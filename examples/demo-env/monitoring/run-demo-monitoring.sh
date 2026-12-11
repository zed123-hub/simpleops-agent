#!/usr/bin/env bash
# 启动演示项目自己的监控（扮演“项目已有的监控系统”，不属于 SimpleOps Agent）：
#
#   demo-blackbox     blackbox_exporter，端口 9115：探测 storefront 的 /healthz
#   demo-prometheus   Prometheus，端口 9190：采集主机、应用指标，按 rules/ 里的规则产生告警
#   demo-alertmanager Alertmanager，端口 9193：把告警发邮件给项目负责人
#
# 机器上 GitLab 自带的 Prometheus（9090）和 Alertmanager（9093）不动。
# 三个容器都用宿主机网络、限制内存，配置放在 /opt/demo-env/monitoring/。可重复执行：
# 已存在的容器只更新配置并重新加载，不会重建。
#
#   bash monitoring/run-demo-monitoring.sh
#   OWNER_EMAIL=负责人邮箱 bash monitoring/run-demo-monitoring.sh   第一次指定告警收件人
#
# 发邮件需要 SMTP 账号，用 monitoring/set-smtp.sh 设置（密码由你自己输入，不显示、不进日志）。
# 没设置 SMTP 时 Alertmanager 照常运行，告警可以在 http://<虚拟机IP>:9193 看到，只是不发邮件。
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
STATE_DIR="/opt/demo-env/monitoring"
# 浏览器访问用的地址：默认取本机第一个 IP，可用 PUBLIC_HOST 指定
PUBLIC_HOST="${PUBLIC_HOST:-$(hostname -I 2>/dev/null | awk '{print $1}')}"
PUBLIC_HOST="${PUBLIC_HOST:-127.0.0.1}"
PROMETHEUS_IMAGE="${PROMETHEUS_IMAGE:-prom/prometheus:v3.16.0}"        # 2026-11 的稳定版（v3.13 LTS 的新补丁只发了 distroless 镜像，没有 shell）
ALERTMANAGER_IMAGE="${ALERTMANAGER_IMAGE:-prom/alertmanager:v0.35.1}"
BLACKBOX_IMAGE="${BLACKBOX_IMAGE:-prom/blackbox-exporter:v0.30.0}"
# 告警邮件里的时间按这个时区显示，和资源登记里 demo/dev 环境的时区一致
ALERT_TZ="${ALERT_TZ:-Asia/Tokyo}"

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi

install -d -m 755 "$STATE_DIR" "$STATE_DIR/prometheus" "$STATE_DIR/prometheus/rules" "$STATE_DIR/blackbox" \
  "$STATE_DIR/alertmanager" "$STATE_DIR/alertmanager/templates"
install -d -m 750 -o 65534 -g 65534 "$STATE_DIR/alertmanager/secrets"   # 65534 是容器里运行的 nobody

# 告警收件人：第一次用 OWNER_EMAIL 指定，之后记在 owner_email 文件里
if [[ -n "${OWNER_EMAIL:-}" ]]; then echo "$OWNER_EMAIL" > "$STATE_DIR/alertmanager/owner_email"; fi
OWNER_EMAIL="$(cat "$STATE_DIR/alertmanager/owner_email" 2>/dev/null || true)"

# ---- 配置文件 ----
sed "s/__HOST__/$PUBLIC_HOST/g" "$HERE/prometheus.yml" > "$STATE_DIR/prometheus/prometheus.yml"
chmod 644 "$STATE_DIR/prometheus/prometheus.yml"
rm -f "$STATE_DIR/prometheus/rules/"*.yml
install -m 644 "$HERE/rules/"*.yml "$STATE_DIR/prometheus/rules/"
install -m 644 "$HERE/blackbox.yml" "$STATE_DIR/blackbox/blackbox.yml"
install -m 644 "$HERE/templates/"*.tmpl "$STATE_DIR/alertmanager/templates/"
bash "$HERE/render-alertmanager.sh" "$STATE_DIR" "$OWNER_EMAIL"

# 先用镜像自带的工具检查配置和告警规则，有错就停下，不影响正在运行的容器
echo "检查配置"
docker run --rm --entrypoint promtool -v "$STATE_DIR/prometheus:/etc/prometheus:ro,z" \
  "$PROMETHEUS_IMAGE" check config /etc/prometheus/prometheus.yml
docker run --rm --entrypoint amtool -v "$STATE_DIR/alertmanager:/etc/alertmanager:ro,z" \
  "$ALERTMANAGER_IMAGE" check-config /etc/alertmanager/alertmanager.yml

# ---- 容器 ----
exists() { docker ps -a --format '{{.Names}}' | grep -qx "$1"; }
port_busy() { ss -ltn | awk '{print $4}' | grep -qE "[:.]$1\$"; }

if ! exists demo-blackbox; then
  port_busy 9115 && { echo "端口 9115 已被占用" >&2; exit 1; }
  docker run -d --name demo-blackbox --restart unless-stopped --network host --memory 48m \
    -v "$STATE_DIR/blackbox:/etc/blackbox:ro,z" \
    "$BLACKBOX_IMAGE" --config.file=/etc/blackbox/blackbox.yml --web.listen-address=127.0.0.1:9115 >/dev/null
  echo "已启动 demo-blackbox"
fi

if ! exists demo-alertmanager; then
  port_busy 9193 && { echo "端口 9193 已被占用" >&2; exit 1; }
  docker run -d --name demo-alertmanager --restart unless-stopped --network host --memory 64m \
    -v "$STATE_DIR/alertmanager:/etc/alertmanager:ro,z" \
    -e TZ="$ALERT_TZ" -v /usr/share/zoneinfo:/usr/share/zoneinfo:ro \
    -v demo-alertmanager-data:/alertmanager \
    "$ALERTMANAGER_IMAGE" --config.file=/etc/alertmanager/alertmanager.yml --storage.path=/alertmanager \
    --web.listen-address=0.0.0.0:9193 --web.external-url="http://$PUBLIC_HOST:9193" \
    --cluster.listen-address= >/dev/null
  echo "已启动 demo-alertmanager"
fi

if ! exists demo-prometheus; then
  port_busy 9190 && { echo "端口 9190 已被占用" >&2; exit 1; }
  docker run -d --name demo-prometheus --restart unless-stopped --network host --memory 256m \
    -v "$STATE_DIR/prometheus:/etc/prometheus:ro,z" \
    -v demo-prometheus-data:/prometheus \
    "$PROMETHEUS_IMAGE" --config.file=/etc/prometheus/prometheus.yml --storage.tsdb.path=/prometheus \
    --storage.tsdb.retention.time=7d --web.listen-address=0.0.0.0:9190 \
    --web.external-url="http://$PUBLIC_HOST:9190" --web.enable-lifecycle >/dev/null
  echo "已启动 demo-prometheus"
fi

# ---- 已存在的容器：重新加载配置 ----
sleep 3
curl -fsS -X POST http://127.0.0.1:9190/-/reload && echo "Prometheus 配置已重新加载"
curl -fsS -X POST http://127.0.0.1:9193/-/reload && echo "Alertmanager 配置已重新加载"
docker restart demo-blackbox >/dev/null   # blackbox 配置很少变，直接重启

echo -n "检查采集目标"
for _ in $(seq 1 20); do
  up=$(curl -fsS 'http://127.0.0.1:9190/api/v1/targets?state=active' | python3 -c '
import json, sys
t = json.load(sys.stdin)["data"]["activeTargets"]
print(sum(1 for x in t if x["health"] == "up"), len(t))' 2>/dev/null || echo "0 0")
  set -- $up
  if [[ "$1" == "$2" && "$2" != "0" ]]; then break; fi
  echo -n "."; sleep 3
done
echo
curl -fsS 'http://127.0.0.1:9190/api/v1/targets?state=active' | python3 -c '
import json, sys
for x in json.load(sys.stdin)["data"]["activeTargets"]:
    print("  %-22s %-5s %s %s" % (x["labels"]["job"], x["health"], x["scrapeUrl"], x.get("lastError", "")))'
echo "Prometheus：http://$PUBLIC_HOST:9190    Alertmanager：http://$PUBLIC_HOST:9193"
[[ -n "$OWNER_EMAIL" ]] && echo "告警收件人：$OWNER_EMAIL" || echo "还没有设置告警收件人（OWNER_EMAIL）"
