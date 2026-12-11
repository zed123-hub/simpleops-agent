#!/usr/bin/env bash
# 告警演练：在演示虚拟机上安全地制造五类告警，时间到了自动恢复（项目一侧的工具，不属于 SimpleOps Agent）。
#
#   bash alerting/drill.sh port    [分钟]   应用端口挂了：storefront 缩到 0 个副本（默认 3 分钟）
#   bash alerting/drill.sh cpu     [分钟]   CPU > 90%：每个核跑一个最低优先级（nice 19）的空循环（默认 5 分钟）
#   bash alerting/drill.sh memory  [分钟]   内存 > 90%：逐步占用内存到使用率约 92%，始终留 150 MB 余量（默认 4 分钟）
#   bash alerting/drill.sh disk    [分钟]   磁盘 > 90%：建一个 256 MB 的临时数据盘，写到 95%（默认 4 分钟）
#   bash alerting/drill.sh network [分钟]   网络负载高：从 storefront 持续下载，k3s 网桥 cni0 约 20 MB/s（默认 5 分钟）
#   bash alerting/drill.sh stop             立刻结束正在进行的演练并恢复
#
# 规则里大多有“持续 2 分钟”，所以演练开始后 2～4 分钟告警才会触发，结束后 1～2 分钟告警恢复，
# 负责人邮箱会先后收到“告警”和“已恢复”两封邮件。
# 同一时间只能跑一个演练。按 Ctrl+C 或执行 stop 都会恢复原状。
set -euo pipefail
export KUBECONFIG="${KUBECONFIG:-/etc/rancher/k3s-simpleops/k3s.yaml}"
KUBECTL="/usr/local/bin/kubectl"
PIDFILE="/run/demo-drill.pid"
# storefront 的地址：默认本机第一个 IP 的 30080 端口，可用 APP_URL 指定
APP_URL="${APP_URL:-http://$(hostname -I 2>/dev/null | awk '{print $1}'):30080}"
DISK_IMG="/var/tmp/demo-drill-disk.img"
DISK_MNT="/mnt/demo-drill-disk"

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi
kind="${1:-}"
minutes="${2:-}"

if [[ "$kind" == "stop" ]]; then
  if [[ -f "$PIDFILE" ]] && kill -0 "$(cat "$PIDFILE")" 2>/dev/null; then
    kill -TERM "$(cat "$PIDFILE")" && echo "已通知演练结束，正在恢复"
  else
    echo "没有正在进行的演练"
  fi
  exit 0
fi

case "$kind" in
  port) minutes="${minutes:-3}" ;;
  cpu | network) minutes="${minutes:-5}" ;;
  memory | disk) minutes="${minutes:-4}" ;;
  *) sed -n '2,15p' "$0"; exit 1 ;;
esac
if [[ -f "$PIDFILE" ]] && kill -0 "$(cat "$PIDFILE")" 2>/dev/null; then
  echo "已有演练在进行（进程 $(cat "$PIDFILE")），先执行：bash $0 stop" >&2
  exit 1
fi
echo $$ > "$PIDFILE"

children=()
cleanup() {
  trap - EXIT INT TERM
  echo
  echo "== 结束演练，恢复原状"
  for pid in "${children[@]:-}"; do
    [[ -n "$pid" ]] || continue
    pkill -P "$pid" 2>/dev/null || true   # 先结束它的子进程（例如正在下载的 curl）
    kill "$pid" 2>/dev/null || true
  done
  wait 2>/dev/null || true
  case "$kind" in
    port)
      "$KUBECTL" -n demo-shop scale deployment storefront --replicas=1 >/dev/null
      "$KUBECTL" -n demo-shop rollout status deployment/storefront --timeout=180s || true
      ;;
    disk)
      umount "$DISK_MNT" 2>/dev/null || true
      rm -f "$DISK_IMG"
      rmdir "$DISK_MNT" 2>/dev/null || true
      ;;
  esac
  rm -f "$PIDFILE"
  echo "已恢复。告警会在 1～2 分钟内变成“已恢复”。"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

usage() { awk '/MemTotal/{t=$2}/MemAvailable/{a=$2}END{printf "%.1f",(1-a/t)*100}' /proc/meminfo; }
echo "== 开始演练：$kind，持续 $minutes 分钟（$(date '+%H:%M:%S') 开始）"

case "$kind" in
  port)
    "$KUBECTL" -n demo-shop scale deployment storefront --replicas=0
    echo "storefront 已缩到 0 个副本，$APP_URL/healthz 现在应该连不上"
    ;;

  cpu)
    for _ in $(seq "$(nproc)"); do
      nice -n 19 sh -c 'while :; do :; done' &
      children+=($!)
    done
    echo "已在 $(nproc) 个核上各跑一个 nice 19 的空循环（其它程序需要 CPU 时会优先让给它们）"
    ;;

  memory)
    # 用一个 Python 进程按需占用内存：低于 92% 就再占 32 MB，可用内存少于 150 MB 就释放一块
    python3 - <<'PY' &
import time
def meminfo():
    info = {}
    with open("/proc/meminfo") as f:
        for line in f:
            k, v = line.split(":")
            info[k] = int(v.split()[0])  # KB
    return info["MemTotal"], info["MemAvailable"]
blocks, chunk = [], 32 * 1024 * 1024
while True:
    total, avail = meminfo()
    usage = (1 - avail / total) * 100
    if avail < 150 * 1024 and blocks:
        blocks.pop()                       # 余量不够了，先还回去一块
    elif usage < 92 and avail > 150 * 1024 + chunk // 1024:
        blocks.append(b"\x01" * chunk)     # 写满内容，确保真的占用物理内存
    time.sleep(2)
PY
    children+=($!)
    echo "开始逐步占用内存（目标使用率约 92%，至少留 150 MB），当前使用率 $(usage)%"
    ;;

  disk)
    install -d "$DISK_MNT"
    fallocate -l 256M "$DISK_IMG"
    mkfs.ext4 -q -F "$DISK_IMG"
    mount -o loop "$DISK_IMG" "$DISK_MNT"
    avail_kb=$(df -k --output=avail "$DISK_MNT" | tail -1)
    size_kb=$(df -k --output=size "$DISK_MNT" | tail -1)
    fill_kb=$(( avail_kb - size_kb * 5 / 100 ))
    fallocate -l "${fill_kb}K" "$DISK_MNT/fill.bin"
    df -h "$DISK_MNT"
    echo "临时数据盘 $DISK_MNT 已写到约 95%（演练结束后卸载并删除，不影响系统盘）"
    ;;

  network)
    (
      while :; do
        curl -s --limit-rate 20M -o /dev/null "$APP_URL/download?mb=4096" || sleep 2
      done
    ) &
    children+=($!)
    echo "开始从 storefront 下载数据（限速 20 MB/s），流量经过 k3s 网桥 cni0"
    ;;
esac

end=$(( $(date +%s) + minutes * 60 ))
while (( $(date +%s) < end )); do
  left=$(( end - $(date +%s) ))
  case "$kind" in
    memory) printf '\r剩余 %3d 秒，内存使用率 %s%%   ' "$left" "$(usage)" ;;
    *) printf '\r剩余 %3d 秒   ' "$left" ;;
  esac
  sleep 5
done
