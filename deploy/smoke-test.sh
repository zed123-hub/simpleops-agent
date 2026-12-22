#!/usr/bin/env bash
# 部署后的冒烟测试：通过真实接口新建会话、提问，打印每一步事件（不打印令牌和逐字输出）。
#
#   bash /usr/share/simpleops-agent/deploy/smoke-test.sh                 用默认问题
#   bash /usr/share/simpleops-agent/deploy/smoke-test.sh "磁盘还剩多少？"  用自己的问题
# 会话建在 default / default（新装时的项目和环境）；改过 id 的用 SIMPLEOPS_PROJECT、SIMPLEOPS_ENV 指定。
set -euo pipefail

BASE="${BASE:-http://127.0.0.1:18800}"
set -a; source /etc/simpleops-agent/simpleops.env; set +a
AUTH="Authorization: Bearer ${SIMPLEOPS_ACCESS_TOKEN:-}"

if [[ $# -eq 0 ]]; then
  set -- "最近一小时 CPU 使用率怎么样？" "磁盘还剩多少空间？" "你好，你能做什么？"
fi

echo "健康检查：$(curl -fs "$BASE/healthz")"
echo "系统信息：$(curl -fs -H "$AUTH" "$BASE/api/v1/info")"

CONV_ID=$(curl -fs -H "$AUTH" -H 'Content-Type: application/json' \
  -d "{\"project_id\":\"${SIMPLEOPS_PROJECT:-default}\",\"environment\":\"${SIMPLEOPS_ENV:-default}\",\"title\":\"部署冒烟测试\"}" \
  "$BASE/api/v1/conversations" | python3 -c 'import sys, json; print(json.load(sys.stdin)["id"])')
echo "新建会话：$CONV_ID"

for question in "$@"; do
  echo
  echo "===== 问题：$question"
  body=$(python3 -c 'import json, sys; print(json.dumps({"content": sys.argv[1]}, ensure_ascii=False))' "$question")
  # 去掉逐字输出的 answer_delta 事件，只看工具步骤和最终结果（done 事件里有完整答复和来源）。
  curl -sN -H "$AUTH" -H 'Content-Type: application/json' -d "$body" \
    "$BASE/api/v1/conversations/$CONV_ID/messages" | grep -v -e '^event: answer_delta' -e '^data: {"text"' -e '^$' || true
done
