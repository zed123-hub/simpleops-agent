#!/usr/bin/env bash
# 备份内置数据库（以 root 执行）。simpleops-db-backup.timer 每天 03:30 自动调用，也可以随时手动执行：
#
#   bash /usr/share/simpleops-agent/deploy/backup-db.sh               备份到 /var/lib/simpleops-agent/backups/
#   bash /usr/share/simpleops-agent/deploy/backup-db.sh pre-upgrade   文件名带上说明，例如升级前手动备份
#
# 在容器里执行 pg_dump（自定义格式，自带压缩），文件名 simpleops-年月日-时分秒.dump，只保留最近 7 份
# （环境变量 SIMPLEOPS_BACKUP_KEEP 可以改）。结果写进 last-backup.json，“设定 › 数据库”页面和
# simpleops-check db 读它显示“最近一次备份”。恢复用 restore-db.sh。
# 只用于内置数据库；外部数据库的备份由数据库管理员负责。
set -euo pipefail

PG_ENV="/etc/simpleops-agent/postgres.env"
BACKUP_DIR="${SIMPLEOPS_BACKUP_DIR:-/var/lib/simpleops-agent/backups}"
KEEP="${SIMPLEOPS_BACKUP_KEEP:-7}"
CONTAINER="simpleops-postgres"
LABEL="${1:-}"

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi
if [[ ! -f "$PG_ENV" ]]; then echo "没有 $PG_ENV：这台机器没有安装内置数据库" >&2; exit 1; fi
# shellcheck disable=SC1090
source "$PG_ENV"
CLI="${SIMPLEOPS_CONTAINER_CLI:-$(command -v docker || command -v podman || true)}"
if [[ -z "$CLI" ]]; then echo "找不到 docker 或 podman" >&2; exit 1; fi
if [[ -n "$LABEL" && ! "$LABEL" =~ ^[A-Za-z0-9_-]+$ ]]; then echo "说明只能用字母、数字、- 和 _" >&2; exit 1; fi

install -d -m 750 -o root -g simpleops-agent "$BACKUP_DIR"
name="simpleops-$(date +%Y%m%d-%H%M%S)${LABEL:+-$LABEL}.dump"
part="$BACKUP_DIR/.$name.part"
errlog="$(mktemp)"
trap 'rm -f "$part" "$errlog"' EXIT

# write_status 写 last-backup.json（先写临时文件再改名，页面不会读到写了一半的文件）。
write_status() {
  local ok="$1" file="$2" bytes="$3" message="$4"
  # 消息里去掉引号、反斜杠和换行，保证是合法的 JSON。
  message="$(printf '%s' "$message" | tr -d '"\\' | tr '\r\n\t' '   ' | cut -c1-300)"
  printf '{"at":"%s","file":"%s","bytes":%s,"ok":%s,"message":"%s"}\n' \
    "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$file" "$bytes" "$ok" "$message" > "$BACKUP_DIR/.last-backup.json"
  chown root:simpleops-agent "$BACKUP_DIR/.last-backup.json"
  chmod 640 "$BACKUP_DIR/.last-backup.json"
  mv "$BACKUP_DIR/.last-backup.json" "$BACKUP_DIR/last-backup.json"
}

if ! "$CLI" exec "$CONTAINER" pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc > "$part" 2> "$errlog"; then
  msg="备份失败：$(cat "$errlog")"
  write_status false "" 0 "$msg"
  echo "$msg" >&2
  echo "内置数据库在运行吗？查看：systemctl status simpleops-postgres" >&2
  exit 1
fi
mv "$part" "$BACKUP_DIR/$name"
chown root:simpleops-agent "$BACKUP_DIR/$name"
chmod 640 "$BACKUP_DIR/$name"
bytes="$(stat -c %s "$BACKUP_DIR/$name")"

# 只保留最近 KEEP 份（文件名里是时间，按名字排序就是按时间排序）。
mapfile -t files < <(find "$BACKUP_DIR" -maxdepth 1 -name 'simpleops-*.dump' -printf '%f\n' | sort)
removed=0
while (( ${#files[@]} - removed > KEEP )); do
  rm -f "$BACKUP_DIR/${files[$removed]}"
  removed=$((removed + 1))
done

write_status true "$name" "$bytes" "成功"
if (( removed > 0 )); then
  echo "已备份：$BACKUP_DIR/$name（$bytes 字节），清理了 $removed 份旧备份"
else
  echo "已备份：$BACKUP_DIR/$name（$bytes 字节）"
fi
