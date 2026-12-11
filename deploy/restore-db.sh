#!/usr/bin/env bash
# 用备份恢复内置数据库（以 root 执行）。会用备份里的数据覆盖现在的数据，所以要确认。
#
#   ls /var/lib/simpleops-agent/backups/                               看有哪些备份
#   bash /usr/share/simpleops-agent/deploy/restore-db.sh /var/lib/simpleops-agent/backups/simpleops-20261209-033000.dump
#   加 -y 跳过确认（自动化脚本里用）
#
# 步骤：检查备份文件能读 → 确认 → 停 Agent → 先把现在的数据再备份一份（pre-restore）
#       → 清空数据库 → 从备份恢复 → 启动 Agent。
# 页面上不提供恢复按钮：恢复会覆盖数据，应该由管理员在终端上确认后执行。
# 只用于内置数据库；外部数据库的恢复由数据库管理员负责。
set -euo pipefail

PG_ENV="/etc/simpleops-agent/postgres.env"
CONTAINER="simpleops-postgres"
DEPLOY_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
YES=false
FILE=""
for arg in "$@"; do
  case "$arg" in
    -y|--yes) YES=true ;;
    *) FILE="$arg" ;;
  esac
done

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi
if [[ -z "$FILE" ]]; then
  echo "用法：bash restore-db.sh <备份文件> [-y]" >&2
  echo "现有备份：" >&2
  ls -lh /var/lib/simpleops-agent/backups/simpleops-*.dump 2>/dev/null >&2 || echo "  （没有）" >&2
  exit 1
fi
if [[ ! -f "$FILE" ]]; then echo "找不到备份文件 $FILE" >&2; exit 1; fi
if [[ ! -f "$PG_ENV" ]]; then echo "没有 $PG_ENV：这台机器没有安装内置数据库" >&2; exit 1; fi
# shellcheck disable=SC1090
source "$PG_ENV"
CLI="${SIMPLEOPS_CONTAINER_CLI:-$(command -v docker || command -v podman || true)}"
if ! systemctl is-active --quiet simpleops-postgres; then
  echo "内置数据库没有运行，请先启动：systemctl start simpleops-postgres" >&2
  exit 1
fi

echo "==> 检查备份文件"
if ! "$CLI" exec -i "$CONTAINER" pg_restore --list < "$FILE" > /dev/null; then
  echo "这不是有效的数据库备份（需要 backup-db.sh 生成的 .dump 文件），没有做任何修改。" >&2
  exit 1
fi
echo "备份文件可以读取：$FILE（$(stat -c %s "$FILE") 字节，$(date -d "@$(stat -c %Y "$FILE")" '+%F %T')）"

if ! $YES; then
  echo
  echo "恢复会用这份备份覆盖数据库里现在的全部数据（会话、故障、知识库、令牌、操作日志……）。"
  echo "恢复前会自动把现在的数据再备份一份。"
  read -r -p "确认恢复请输入 yes：" answer
  if [[ "$answer" != "yes" ]]; then echo "已取消，没有做任何修改。"; exit 1; fi
fi

echo "==> 停止 Agent"
systemctl stop simpleops-agent 2>/dev/null || true

echo "==> 先备份现在的数据"
if ! bash "$DEPLOY_DIR/backup-db.sh" pre-restore; then
  echo "备份现在的数据失败，已取消恢复，没有做任何修改。" >&2
  systemctl start simpleops-agent 2>/dev/null || true
  exit 1
fi

echo "==> 清空数据库并从备份恢复"
"$CLI" exec "$CONTAINER" dropdb -U "$POSTGRES_USER" --force "$POSTGRES_DB"
"$CLI" exec "$CONTAINER" createdb -U "$POSTGRES_USER" -E UTF8 -T template0 "$POSTGRES_DB"
if ! "$CLI" exec -i "$CONTAINER" pg_restore -U "$POSTGRES_USER" -d "$POSTGRES_DB" --no-owner --exit-on-error < "$FILE"; then
  echo >&2
  echo "恢复失败，数据库现在可能不完整，Agent 没有启动。" >&2
  echo "可以用刚才自动做的备份恢复回去（backups 目录里最新的 *-pre-restore.dump）：" >&2
  ls -1t /var/lib/simpleops-agent/backups/*-pre-restore.dump 2>/dev/null | head -n1 | sed 's/^/  bash restore-db.sh /' >&2
  exit 1
fi

echo "==> 启动 Agent"
systemctl start simpleops-agent
echo "恢复完成。启动时会自动检查数据库和表结构版本：journalctl -u simpleops-agent -n 20"
