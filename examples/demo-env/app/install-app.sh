#!/usr/bin/env bash
# 部署演示项目的业务应用 storefront（扮演“项目自己的应用”，不属于 SimpleOps Agent）。
#   bash app/install-app.sh        在虚拟机上以 root 执行，可重复执行（代码有改动时会滚动重启）
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
export KUBECONFIG="${KUBECONFIG:-/etc/rancher/k3s-simpleops/k3s.yaml}"
KUBECTL="/usr/local/bin/kubectl"

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi

# 代码放进 ConfigMap；内容变了就给 Deployment 打上新的哈希注解，触发滚动重启
"$KUBECTL" -n demo-shop create configmap storefront-code --from-file=storefront.py="$HERE/storefront.py" \
  --dry-run=client -o yaml | "$KUBECTL" apply -f -
"$KUBECTL" apply -f "$HERE/storefront.yaml"
hash=$(sha256sum "$HERE/storefront.py" | cut -c1-12)
"$KUBECTL" -n demo-shop patch deployment storefront --type merge \
  -p "{\"spec\":{\"template\":{\"metadata\":{\"annotations\":{\"demo-env/code-hash\":\"$hash\"}}}}}" >/dev/null

echo "等待 storefront 就绪（第一次要拉 python:3.12-alpine 镜像）"
"$KUBECTL" -n demo-shop rollout status deployment/storefront --timeout=300s
"$KUBECTL" -n demo-shop rollout status deployment/shopper --timeout=180s
# storefront 的 NodePort 从哪个地址访问：默认取本机第一个 IP，可用 APP_HOST 指定
APP_HOST="${APP_HOST:-$(hostname -I 2>/dev/null | awk '{print $1}')}"
APP_HOST="${APP_HOST:-127.0.0.1}"
for _ in $(seq 1 10); do
  if curl -fsS --max-time 5 "http://$APP_HOST:30080/healthz" >/dev/null; then
    echo "storefront 可以访问：http://$APP_HOST:30080/"
    exit 0
  fi
  sleep 3
done
echo "storefront 部署好了，但 http://$APP_HOST:30080/healthz 访问不了，请检查 NodePort" >&2
exit 1
