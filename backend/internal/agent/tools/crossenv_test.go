package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// crossEnvInventory 登记一个项目三个环境：dev、stg 各有一个 Prometheus（指向同一个假服务，按标签区分），prod 不允许别的环境来查。
func crossEnvInventory(t *testing.T, promURL string) *inventory.Inventory {
	t.Helper()
	env := func(id, name string, isolated bool) string {
		return fmt.Sprintf(`{"id": %q, "name": %q, "timezone": "Asia/Tokyo", "isolated": %t,
      "hosts": [{"id": "web-01", "name": "%s-web-01", "address": "10.0.0.1", "ssh": {"user": "ro", "auth_method": "password", "credential_ref": "env:X", "insecure_skip_host_key_check": true}}],
      "middlewares": [{"id": "prom", "type": "prometheus", "name": "Prometheus %s", "url": "%s/%s"}]}`, id, name, isolated, id, id, promURL, id)
	}
	inv, err := inventory.Parse([]byte(fmt.Sprintf(`{"version": 1, "projects": [{"id": "demo", "name": "演示项目", "environments": [%s, %s, %s]}]}`,
		env("dev", "开发环境", false), env("stg", "预发环境", false), env("prod", "生产环境", true))))
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

// fakeProm 记下每个环境的 Prometheus 收到的查询（路径前缀就是环境 ID）。
type fakeProm struct {
	mu   sync.Mutex
	hits map[string]int
}

func (f *fakeProm) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		env := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")[0]
		f.mu.Lock()
		f.hits[env]++
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"env":%q},"value":[1700000000,"1"]}]}}`, env)
	}))
	t.Cleanup(srv.Close)
	return srv
}

type auditLog struct {
	mu      sync.Mutex
	entries []CrossEnvQuery
}

func (a *auditLog) auditor() *Auditor {
	return &Auditor{Record: func(_ context.Context, q CrossEnvQuery) error {
		a.mu.Lock()
		a.entries = append(a.entries, q)
		a.mu.Unlock()
		return nil
	}}
}

func callTool(t *testing.T, ts *Toolset, name, args string) Output {
	t.Helper()
	tl := findTool(t, ts, name)
	if tl == nil {
		t.Fatalf("没有工具 %s", name)
	}
	raw, err := tl.InvokableRun(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	var out Output
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCrossEnvQuery(t *testing.T) {
	prom := &fakeProm{hits: map[string]int{}}
	srv := prom.server(t)
	inv := crossEnvInventory(t, srv.URL)
	audit := &auditLog{}
	recorder := evidence.NewRecorder()
	ts, err := Build(context.Background(), Deps{Inventory: inv, Auditor: audit.auditor()},
		Turn{Scope: inventory.Scope{ProjectID: "demo", Environment: "dev"}, Recorder: recorder, Actor: "alice", ConversationID: 7})
	if err != nil {
		t.Fatal(err)
	}
	if len(ts.OtherEnvs) != 1 || ts.OtherEnvs[0].Environment != "stg" || len(ts.Isolated) != 1 || ts.CrossEnvOff {
		t.Fatalf("其他环境不对：%+v %+v %v", ts.OtherEnvs, ts.Isolated, ts.CrossEnvOff)
	}

	// 不填 environment：查当前环境，不记操作日志，证据上不标环境
	out := callTool(t, ts, NameQueryPrometheus, `{"promql":"up"}`)
	if out.Status != "ok" || prom.hits["dev"] != 1 {
		t.Fatalf("查当前环境：%+v %v", out, prom.hits)
	}
	// 填 stg：查 stg 的 Prometheus，证据标着来自预发环境，记一条操作日志
	out = callTool(t, ts, NameQueryPrometheus, `{"promql":"up","environment":"stg"}`)
	if out.Status != "ok" || prom.hits["stg"] != 1 {
		t.Fatalf("查 stg：%+v %v", out, prom.hits)
	}
	items := recorder.All()
	last := items[len(items)-1]
	if last.Environment != "stg" || last.EnvironmentName != "预发环境" || !strings.HasPrefix(last.Target, "demo/stg/") {
		t.Fatalf("跨环境的证据要标环境：%+v", last)
	}
	if items[0].Environment != "" {
		t.Fatalf("当前环境的证据不标环境：%+v", items[0])
	}
	// 资源登记也能看别的环境，并提示 MCP 只能在那边用
	out = callTool(t, ts, NameListResources, `{"environment":"stg"}`)
	if data, _ := json.Marshal(out.Data); out.Status != "ok" || !strings.Contains(string(data), "stg-web-01") || !strings.Contains(string(data), "MCP") {
		t.Fatalf("看 stg 的登记：%+v", out)
	}

	// prod 不允许别的环境来查：拒绝，不发请求，也记操作日志
	out = callTool(t, ts, NameQueryPrometheus, `{"promql":"up","environment":"prod"}`)
	if out.Status != "denied" || prom.hits["prod"] != 0 {
		t.Fatalf("prod 应拒绝：%+v %v", out, prom.hits)
	}
	// 没有的环境：拒绝
	if out = callTool(t, ts, NameRunCommand, `{"host_id":"web-01","command":"uptime","environment":"nope"}`); out.Status != "denied" {
		t.Fatalf("没有的环境应拒绝：%+v", out)
	}

	audit.mu.Lock()
	defer audit.mu.Unlock()
	if len(audit.entries) != 4 {
		t.Fatalf("跨环境查询应记 4 条操作日志（stg 两次、prod、nope），实际 %+v", audit.entries)
	}
	first := audit.entries[0]
	if first.Actor != "alice" || first.ConversationID != 7 || first.From.Environment != "dev" || first.To.Environment != "stg" ||
		first.Tool != NameQueryPrometheus || first.Query != "up" || first.Status != "ok" {
		t.Fatalf("操作日志内容不对：%+v", first)
	}
	if audit.entries[2].To.Environment != "prod" || audit.entries[2].Status != "denied" {
		t.Fatalf("被拒绝的也要记：%+v", audit.entries[2])
	}
}

// 没人看着的回答只查自己的环境；任务打开“允许查别的环境”后可以查（隔离的环境照样不行）。
func TestCrossEnvUnattended(t *testing.T) {
	prom := &fakeProm{hits: map[string]int{}}
	srv := prom.server(t)
	inv := crossEnvInventory(t, srv.URL)
	build := func(crossEnv bool) *Toolset {
		ts, err := Build(context.Background(), Deps{Inventory: inv},
			Turn{Scope: inventory.Scope{ProjectID: "demo", Environment: "dev"}, Recorder: evidence.NewRecorder(), Unattended: true, CrossEnv: crossEnv})
		if err != nil {
			t.Fatal(err)
		}
		return ts
	}
	ts := build(false)
	if !ts.CrossEnvOff || len(ts.OtherEnvs) != 0 {
		t.Fatalf("没人看着时不该有可查的其他环境：%+v", ts.OtherEnvs)
	}
	if out := callTool(t, ts, NameQueryPrometheus, `{"promql":"up","environment":"stg"}`); out.Status != "denied" || prom.hits["stg"] != 0 {
		t.Fatalf("没人看着时应拒绝：%+v", out)
	}
	ts = build(true)
	if out := callTool(t, ts, NameQueryPrometheus, `{"promql":"up","environment":"stg"}`); out.Status != "ok" || prom.hits["stg"] != 1 {
		t.Fatalf("打开了允许查别的环境应能查：%+v", out)
	}
	if out := callTool(t, ts, NameQueryPrometheus, `{"promql":"up","environment":"prod"}`); out.Status != "denied" {
		t.Fatalf("隔离的环境照样不行：%+v", out)
	}
}

// 那个环境停用了的工具，从这边也查不了。
type offIn struct{ env string }

func (o offIn) BuiltinDisabled(name string) bool {
	return o.env == "stg" && name == NameQueryPrometheus
}
func (offIn) ServerDisabled(string) bool          { return false }
func (offIn) MCPToolDisabled(string, string) bool { return false }

func TestCrossEnvRespectsSwitchesThere(t *testing.T) {
	prom := &fakeProm{hits: map[string]int{}}
	srv := prom.server(t)
	inv := crossEnvInventory(t, srv.URL)
	ts, err := Build(context.Background(), Deps{Inventory: inv}, Turn{
		Scope: inventory.Scope{ProjectID: "demo", Environment: "dev"}, Recorder: evidence.NewRecorder(),
		SwitchesFor: func(_ context.Context, s inventory.Scope) (Switches, error) { return offIn{env: s.Environment}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if out := callTool(t, ts, NameQueryPrometheus, `{"promql":"up","environment":"stg"}`); out.Status != "denied" || prom.hits["stg"] != 0 {
		t.Fatalf("stg 停用了 Prometheus 查询，从 dev 也不能查：%+v", out)
	}
}

func TestNormalizeAndDiff(t *testing.T) {
	words := [][2]string{{"10.0.0.1", "<HOST_ADDR>"}, {"dev-web01", "<HOST_NAME>"}, {"web-01", "<HOST>"}, {"开发环境", "<ENV_NAME>"}, {"dev", "<ENV>"}}
	got := normalizeForCompare("server_name dev-web01;\nlisten 10.0.0.1:80;\n\n# devices dev dev\nupstream app-dev {   \npid 1234\n", words,
		[]*regexp.Regexp{regexp.MustCompile(`^pid `)})
	want := []string{"server_name <HOST_NAME>;", "listen <HOST_ADDR>:80;", "# devices <ENV> <ENV>", "upstream app-<ENV> {"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("换占位符不对：\n%s", strings.Join(got, "\n"))
	}

	a := []string{"a", "timeout 30", "c", "d"}
	b := []string{"a", "timeout 60", "c", "d", "e"}
	if d := diffLines(a, b); strings.Join(d, "|") != "- timeout 30|+ timeout 60|+ e" {
		t.Fatalf("差异不对：%v", d)
	}
	if d := diffLines(a, a); len(d) != 0 {
		t.Fatalf("一样时应没有差异：%v", d)
	}
}

// 环境比对：只有能跨环境时提供；比对目标里有隔离的环境时那一台被拒绝，其余照常。
func TestCompareEnvironmentsAvailability(t *testing.T) {
	prom := &fakeProm{hits: map[string]int{}}
	inv := crossEnvInventory(t, prom.server(t).URL)
	build := func(turn Turn) *Toolset {
		turn.Scope, turn.Recorder = inventory.Scope{ProjectID: "demo", Environment: "dev"}, evidence.NewRecorder()
		ts, err := Build(context.Background(), Deps{Inventory: inv}, turn)
		if err != nil {
			t.Fatal(err)
		}
		return ts
	}
	if findTool(t, build(Turn{Unattended: true}), NameCompareEnvironments) != nil {
		t.Fatal("没人看着又没打开允许查别的环境时不该提供环境比对")
	}
	ts := build(Turn{})
	if findTool(t, ts, NameCompareEnvironments) == nil {
		t.Fatal("有别的环境可查时应提供环境比对")
	}
	out := callTool(t, ts, NameCompareEnvironments, `{"command":"uptime","targets":[{"environment":"dev","host_id":"web-01"}]}`)
	if out.Status != "error" {
		t.Fatalf("只有一台时应报错：%+v", out)
	}
}
