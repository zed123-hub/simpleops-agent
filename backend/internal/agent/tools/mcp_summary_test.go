package tools

import (
	"strings"
	"testing"
)

// kubernetes-mcp-server 的 pods_get 返回的就是这样一整份 YAML（这里删短了）。
const podYAML = `apiVersion: v1
kind: Pod
metadata:
  annotations:
    kubectl.kubernetes.io/restartedAt: "2026-12-20T05:01:02Z"
  labels:
    app: storefront
  name: storefront-7d9c4b-x2k8p
  namespace: shop
spec:
  containers:
  - image: ghcr.io/example/storefront:1.4.2
    name: storefront
  nodeName: worker
status:
  conditions:
  - status: "True"
    type: PodScheduled
  - reason: ContainersNotReady
    status: "False"
    type: Ready
  containerStatuses:
  - name: storefront
    ready: false
    restartCount: 3
    lastState:
      terminated:
        reason: OOMKilled
    state:
      waiting:
        reason: CrashLoopBackOff
  phase: Running
`

func TestMCPSummaryPicksKeyPoints(t *testing.T) {
	cases := []struct {
		name string
		text string
		want []string
		not  []string
	}{
		{"Pod YAML", podYAML,
			[]string{"Pod shop/storefront-7d9c4b-x2k8p", "Running", "节点 worker", "容器 storefront 未就绪", "重启 3 次",
				"CrashLoopBackOff", "上次退出 OOMKilled", "Ready=False（ContainersNotReady）"},
			[]string{"apiVersion", "annotations", "PodScheduled"}},
		{"Deployment JSON",
			`{"kind":"Deployment","metadata":{"name":"storefront","namespace":"shop"},"spec":{"replicas":2},` +
				`"status":{"readyReplicas":1,"availableReplicas":1,"conditions":[{"type":"Available","status":"False","reason":"MinimumReplicasUnavailable"}]}}`,
			[]string{"Deployment shop/storefront", "副本 期望 2、就绪 1、可用 1", "Available=False（MinimumReplicasUnavailable）"}, nil},
		{"Node 正常",
			`{"kind":"Node","metadata":{"name":"worker"},"status":{"conditions":[{"type":"MemoryPressure","status":"False"},{"type":"Ready","status":"True"}]}}`,
			[]string{"Node worker：状态正常"}, nil},
		{"Pod 列表",
			`{"kind":"PodList","items":[{"metadata":{"name":"a"},"status":{"phase":"Running"}},` +
				`{"metadata":{"name":"b"},"status":{"phase":"Running"}},{"metadata":{"name":"c"},"status":{"phase":"Pending"}}]}`,
			[]string{"共 3 个 Pod", "Pending 1", "Running 2"}, nil},
		{"JSON 数组", `[{"title":"业务总览","uid":"abc"},{"title":"日志","uid":"def"}]`,
			[]string{"返回 2 条", "业务总览"}, nil},
		{"表格",
			"NAMESPACE   NAME                      READY   STATUS    RESTARTS\nshop        storefront-7d9c4b-x2k8p   0/1     CrashLoopBackOff   3\nshop        storefront-7d9c4b-q8w2e   1/1     Running   0\nshop        checkout-55f-2kq          1/1     Running   0\n",
			[]string{"共 4 行", "NAMESPACE", "storefront-7d9c4b-x2k8p"}, nil},
		{"一行文字", "dashboard not found", []string{"dashboard not found"}, []string{"共"}},
		{"像 YAML 但不是对象", "kind: of strange\nnote: this is a log line", []string{"kind: of strange"}, nil},
	}
	for _, c := range cases {
		got := mcpSummary(c.text)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s：摘要应包含 %q，得到 %q", c.name, w, got)
			}
		}
		for _, n := range c.not {
			if strings.Contains(got, n) {
				t.Errorf("%s：摘要不应包含 %q，得到 %q", c.name, n, got)
			}
		}
		if len([]rune(got)) > mcpSummaryRunes+1 {
			t.Errorf("%s：摘要太长（%d 字）", c.name, len([]rune(got)))
		}
	}
}
