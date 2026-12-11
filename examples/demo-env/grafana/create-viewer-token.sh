#!/usr/bin/env bash
# 扮演“项目管理者”：在演示 Grafana 里为 Agent 建一个 Viewer 服务账号，生成令牌，
# 直接交给 Agent 保存（/etc/simpleops-agent/credentials/grafana_viewer_token）。令牌不在屏幕上显示。
set -euo pipefail
PORT="${PORT:-3000}"
BASE="http://127.0.0.1:${PORT}"
PASSWORD_FILE="/opt/demo-env/grafana/admin_password"
SA_NAME="simpleops-agent"

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi
# 管理员密码只通过 curl 的配置输入传入，不出现在命令行参数里。
gf() { curl -fsS -K <(printf 'user = "admin:%s"\n' "$(cat "$PASSWORD_FILE")") -H 'Content-Type: application/json' "$@"; }
# 从 JSON 里取一个字段（CentOS 7 自带 python 2.7 即可）。
json_get() { python -c 'import json,sys; sys.stdout.write(str(json.load(sys.stdin)[sys.argv[1]]))' "$1"; }

SA_ID="$(gf "$BASE/api/serviceaccounts/search?query=$SA_NAME" | python -c '
import json,sys
d=json.load(sys.stdin)
ids=[a["id"] for a in d.get("serviceAccounts",[]) if a.get("name")=="'"$SA_NAME"'"]
print(ids[0] if ids else "")')"
if [[ -z "$SA_ID" ]]; then
  SA_ID="$(gf -X POST "$BASE/api/serviceaccounts" -d "{\"name\":\"$SA_NAME\",\"role\":\"Viewer\",\"isDisabled\":false}" | json_get id)"
  echo "已创建服务账号 $SA_NAME（Viewer），id=$SA_ID"
else
  echo "服务账号 $SA_NAME 已存在，id=$SA_ID"
fi

TOKEN_NAME="simpleops-agent-$(date +%Y%m%d%H%M%S)"
gf -X POST "$BASE/api/serviceaccounts/$SA_ID/tokens" -d "{\"name\":\"$TOKEN_NAME\"}" \
  | json_get key \
  | bash /usr/share/simpleops-agent/deploy/set-credential.sh grafana_viewer_token
echo "令牌 $TOKEN_NAME 已交给 Agent。"
