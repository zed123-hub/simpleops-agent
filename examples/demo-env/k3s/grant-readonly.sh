#!/usr/bin/env bash
# 扮演“项目管理者”：在演示 k3s 里为 Agent 建一个只读账号，并把 kubeconfig 放到
# 主机只读账号 simpleops_ro 的家目录。Agent 通过 SSH 登录 simpleops_ro 后，用 kubectl 只读查看集群。
#
# 权限：Kubernetes 自带的 view 角色（能看大部分资源，看不到 Secret），
# 再加上查看节点、存储和资源用量（kubectl top）的权限。不能创建、修改、删除任何东西。
# 令牌不在屏幕上显示。
set -euo pipefail
ADMIN_KUBECONFIG="/etc/rancher/k3s-simpleops/k3s.yaml"
RO_USER="${RO_USER:-simpleops_ro}"
SA="simpleops-agent-ro"
NS="kube-system"
k() { k3s kubectl --kubeconfig "$ADMIN_KUBECONFIG" "$@"; }

if [[ $EUID -ne 0 ]]; then echo "请用 root 执行" >&2; exit 1; fi
id "$RO_USER" >/dev/null

k apply -f - <<YAML
apiVersion: v1
kind: ServiceAccount
metadata: {name: $SA, namespace: $NS}
---
apiVersion: v1
kind: Secret
type: kubernetes.io/service-account-token
metadata:
  name: $SA-token
  namespace: $NS
  annotations: {kubernetes.io/service-account.name: $SA}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: $SA-extra}
rules:
  - apiGroups: [""]
    resources: [nodes, persistentvolumes, namespaces]
    verbs: [get, list, watch]
  - apiGroups: [storage.k8s.io]
    resources: [storageclasses]
    verbs: [get, list, watch]
  - apiGroups: [metrics.k8s.io]
    resources: [pods, nodes]
    verbs: [get, list]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: $SA-view}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: view}
subjects: [{kind: ServiceAccount, name: $SA, namespace: $NS}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: $SA-extra}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: $SA-extra}
subjects: [{kind: ServiceAccount, name: $SA, namespace: $NS}]
YAML

# 等令牌生成。
for _ in $(seq 1 30); do
  if [[ -n "$(k -n "$NS" get secret "$SA-token" -o jsonpath='{.data.token}' 2>/dev/null)" ]]; then break; fi
  sleep 1
done

HOME_DIR="$(getent passwd "$RO_USER" | cut -d: -f6)"
install -d -m 700 -o "$RO_USER" -g "$RO_USER" "$HOME_DIR/.kube"
TMP="$(mktemp)"
trap 'rm -f "$TMP"' EXIT
CA="$(k -n "$NS" get secret "$SA-token" -o jsonpath='{.data.ca\.crt}')"
TOKEN="$(k -n "$NS" get secret "$SA-token" -o jsonpath='{.data.token}' | base64 -d)"
cat > "$TMP" <<KCFG
apiVersion: v1
kind: Config
clusters:
  - name: demo-k3s
    cluster: {server: "https://127.0.0.1:6443", certificate-authority-data: "$CA"}
users:
  - name: $SA
    user: {token: "$TOKEN"}
contexts:
  - name: demo-k3s
    context: {cluster: demo-k3s, user: $SA}
current-context: demo-k3s
KCFG
unset TOKEN
install -m 600 -o "$RO_USER" -g "$RO_USER" "$TMP" "$HOME_DIR/.kube/config"
command -v restorecon >/dev/null && restorecon -R "$HOME_DIR/.kube" || true

# 注意：CentOS 7 的 sudo 默认 PATH（secure_path）不含 /usr/local/bin，所以下面写完整路径。
echo "kubeconfig 已放到 $HOME_DIR/.kube/config（属主 $RO_USER，权限 600）。验证："
sudo -H -u "$RO_USER" /usr/local/bin/kubectl get pods -n demo-shop
echo -n "能看 Secret 吗（应为 no）："; sudo -H -u "$RO_USER" /usr/local/bin/kubectl auth can-i list secrets -A || true
echo -n "能删 Pod 吗（应为 no）：";  sudo -H -u "$RO_USER" /usr/local/bin/kubectl auth can-i delete pods -n demo-shop || true
