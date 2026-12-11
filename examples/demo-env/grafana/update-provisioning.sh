#!/usr/bin/env bash
# 把 provisioning/ 里的数据源和看板更新到已经在运行的 demo-grafana，并重启它让改动生效。
#   bash grafana/update-provisioning.sh
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
STATE_DIR="/opt/demo-env/grafana"
PORT="${PORT:-3000}"
if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi
rm -rf "$STATE_DIR/provisioning.new"
cp -r "$HERE/provisioning" "$STATE_DIR/provisioning.new"
rm -rf "$STATE_DIR/provisioning"
mv "$STATE_DIR/provisioning.new" "$STATE_DIR/provisioning"
docker restart demo-grafana >/dev/null
echo -n "等待 Grafana 重启"
for _ in $(seq 1 60); do
  if curl -fsS "http://127.0.0.1:${PORT}/api/health" >/dev/null 2>&1; then echo " 完成"; break; fi
  echo -n "."; sleep 2
done
echo "看板："
curl -fsS "http://127.0.0.1:${PORT}/api/search?type=dash-db" | python3 -c '
import json, sys
for d in json.load(sys.stdin): print("  %s  /d/%s" % (d["title"], d["uid"]))'
echo "数据源："
curl -fsS "http://127.0.0.1:${PORT}/api/datasources" 2>/dev/null | python3 -c '
import json, sys
for d in json.load(sys.stdin): print("  %s  %s  %s" % (d["name"], d["type"], d["url"]))' || echo "  （匿名用户看不到数据源列表，可以登录后在 Connections 里看）"
