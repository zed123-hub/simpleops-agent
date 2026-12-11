#!/usr/bin/env bash
# 安装演示环境自己的 k3s（扮演“项目自己的 Kubernetes”，不属于 SimpleOps Agent）。
#
# 和机器上可能存在的其它 k3s 完全分开：
#   - systemd 服务名 k3s-simpleops（INSTALL_K3S_NAME=simpleops）；
#   - 数据目录 /var/lib/rancher/k3s-simpleops，kubeconfig 在 /etc/rancher/k3s-simpleops/k3s.yaml；
#   - 关闭 traefik 和 servicelb，节省内存。
#
# 版本：默认 v1.34.13+k3s1（已在演示虚拟机 CentOS 7 / cgroup v1 上验证可用；太新的版本可能不再支持 cgroup v1）。
# 可用 K3S_VERSION=v1.xx.x+k3s1 指定其它版本。
set -euo pipefail
DATA_DIR="/var/lib/rancher/k3s-simpleops"
KUBECONFIG_PATH="/etc/rancher/k3s-simpleops/k3s.yaml"

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi
if systemctl is-active --quiet k3s; then
  echo "另一个 k3s 服务（k3s.service）正在运行，请先停止它，避免端口冲突" >&2
  exit 1
fi

K3S_VERSION="${K3S_VERSION:-v1.34.13+k3s1}"
echo "k3s 版本：$K3S_VERSION"

export INSTALL_K3S_NAME=simpleops
export INSTALL_K3S_VERSION="$K3S_VERSION"
export INSTALL_K3S_EXEC="server --data-dir ${DATA_DIR} --write-kubeconfig ${KUBECONFIG_PATH} --write-kubeconfig-mode 600 --disable traefik --disable servicelb --node-name vm-01"
# 已经装过 k3s-selinux 时不再用 yum 安装（CentOS 7 的软件源已归档，yum 可能失败）。
if rpm -q k3s-selinux >/dev/null 2>&1; then export INSTALL_K3S_SKIP_SELINUX_RPM=true; fi

if ! curl -sfL https://get.k3s.io -o /tmp/k3s-install.sh; then
  echo "官方地址下载失败，改用国内镜像"
  curl -sfL https://rancher-mirror.rancher.cn/k3s/k3s-install.sh -o /tmp/k3s-install.sh
  export INSTALL_K3S_MIRROR=cn
fi
sh /tmp/k3s-install.sh

echo -n "等待节点就绪"
for _ in $(seq 1 90); do
  if k3s kubectl --kubeconfig "$KUBECONFIG_PATH" get nodes 2>/dev/null | grep -q ' Ready'; then echo " 完成"; break; fi
  echo -n "."; sleep 2
done
k3s kubectl --kubeconfig "$KUBECONFIG_PATH" get nodes -o wide

# k3s 自带的 kubectl（/usr/local/bin/kubectl 指向 k3s）在没设 KUBECONFIG 时，只要
# /etc/rancher/k3s/k3s.yaml 存在就用它，而那是另一套 k3s 的管理员配置，普通账号也读不了。
# 换成一个小包装：当前用户有 ~/.kube/config 就用自己的，否则行为和原来一样。
# 恢复原样：ln -sf k3s /usr/local/bin/kubectl
KUBECTL=/usr/local/bin/kubectl
if [[ ! -e "$KUBECTL" || ( -L "$KUBECTL" && "$(readlink "$KUBECTL")" == *k3s ) ]]; then
  cat > /tmp/kubectl-wrapper <<'SH'
#!/bin/sh
# demo-env 安装的 kubectl 包装：优先用当前用户自己的 ~/.kube/config。
# 恢复原样：ln -sf k3s /usr/local/bin/kubectl
if [ -z "$KUBECONFIG" ] && [ -r "$HOME/.kube/config" ]; then
  KUBECONFIG="$HOME/.kube/config"
  export KUBECONFIG
fi
# 普通账号读不了 /etc/rancher/k3s 时，k3s 每次都会在 stderr 报 config.yaml.d 权限错误，
# 混进 Agent 看到的输出里。指向一个不存在的配置文件，让它不去读那个目录。
if [ "$(id -u)" != 0 ] && [ ! -x /etc/rancher/k3s ]; then
  K3S_CONFIG_FILE=/nonexistent/k3s-config.yaml
  export K3S_CONFIG_FILE
fi
exec /usr/local/bin/k3s kubectl "$@"
SH
  rm -f "$KUBECTL"
  install -m 755 /tmp/kubectl-wrapper "$KUBECTL"
  rm -f /tmp/kubectl-wrapper
  command -v restorecon >/dev/null && restorecon "$KUBECTL" || true
  echo "已把 $KUBECTL 换成优先使用 ~/.kube/config 的包装脚本"
fi
echo "kubeconfig：$KUBECONFIG_PATH（root 用：export KUBECONFIG=$KUBECONFIG_PATH）"
