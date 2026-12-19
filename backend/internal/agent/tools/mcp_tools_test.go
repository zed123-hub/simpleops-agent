package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/tool"

	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient"
	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient/mcptest"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// mcpTestInventory 登记了一个 MCP 接入：允许 get_alerts、failing_query，以及服务端并不存在的 not_exist。
const mcpTestInventory = `{
  "version": 1,
  "projects": [{"id": "demo", "name": "演示项目", "environments": [{
    "id": "dev", "name": "开发环境", "timezone": "Asia/Tokyo",
    "hosts": [], "middlewares": [{"id": "monitor", "type": "monitoring-suite", "name": "监控平台"}],
    "mcp_servers": [{"id": "monitor-mcp", "name": "监控 MCP", "middleware_id": "monitor",
      "transport": "stdio", "command": "/bin/fake",
      "allowed_tools": ["get_alerts", "failing_query", "not_exist"]}]
  }]}]
}`

// buildMCPTestToolset 用假 MCP 服务组装一轮对话的工具。
func buildMCPTestToolset(t *testing.T) (*Toolset, *evidence.Recorder, *mcptest.Fake) {
	t.Helper()
	return buildMCPTestToolsetFor(t, false)
}

// buildMCPTestToolsetFor 同上，unattended 为 true 时是没人看着的回答（故障自动调查、任务）。
func buildMCPTestToolsetFor(t *testing.T, unattended bool) (*Toolset, *evidence.Recorder, *mcptest.Fake) {
	t.Helper()
	inv, err := inventory.Parse([]byte(mcpTestInventory))
	if err != nil {
		t.Fatal(err)
	}
	fake := &mcptest.Fake{}
	manager := mcpclient.NewManager("test", fake.Dialer())
	t.Cleanup(manager.Close)

	recorder := evidence.NewRecorder()
	ts, err := Build(context.Background(), Deps{Inventory: inv, MCP: manager},
		Turn{Scope: inventory.Scope{ProjectID: "demo", Environment: "dev"}, Recorder: recorder, Unattended: unattended})
	if err != nil {
		t.Fatal(err)
	}
	return ts, recorder, fake
}

// 交给模型的 MCP 结果有长度上限；没人看着的回答（有 token 上限，旧结果每次都要重发）上限更小。
func TestMCPResultForModelIsCapped(t *testing.T) {
	for _, c := range []struct {
		unattended bool
		limit      int
	}{{false, mcpResultForModel}, {true, mcpResultUnattended}} {
		ts, _, _ := buildMCPTestToolsetFor(t, c.unattended)
		raw, err := findTool(t, ts, "mcp_monitor-mcp__get_alerts").InvokableRun(context.Background(), `{"severity":"long"}`)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Data struct {
				Result string `json:"result"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		n := len([]rune(out.Data.Result))
		if n < c.limit || n > c.limit+40 || !strings.Contains(out.Data.Result, "截断") {
			t.Fatalf("unattended=%v：结果应截到 %d 字并注明截断，实际 %d 字", c.unattended, c.limit, n)
		}
	}
}

// findTool 按交给模型的工具名找工具。
func findTool(t *testing.T, ts *Toolset, name string) tool.InvokableTool {
	t.Helper()
	for _, bt := range ts.Tools {
		info, _ := bt.Info(context.Background())
		if info.Name == name {
			return bt.(tool.InvokableTool)
		}
	}
	return nil
}

func TestMCPToolsOnlyExposeAllowedTools(t *testing.T) {
	ts, _, _ := buildMCPTestToolset(t)

	if findTool(t, ts, "mcp_monitor-mcp__get_alerts") == nil {
		t.Fatal("允许的 MCP 工具应该出现在工具列表里")
	}
	if findTool(t, ts, "mcp_monitor-mcp__delete_dashboard") != nil {
		t.Fatal("没允许的写操作工具不应出现在工具列表里")
	}
	if label := ts.Label("mcp_monitor-mcp__get_alerts"); label != "监控 MCP：get_alerts" {
		t.Fatalf("工具显示名不对：%q", label)
	}
	if len(ts.Unavailable) != 1 || !strings.Contains(ts.Unavailable[0], "not_exist") {
		t.Fatalf("应提示登记了但服务端没有的工具，得到 %v", ts.Unavailable)
	}
}

func TestMCPToolCallIsRecordedAsEvidence(t *testing.T) {
	ts, recorder, _ := buildMCPTestToolset(t)
	ctx := context.Background()

	raw, err := findTool(t, ts, "mcp_monitor-mcp__get_alerts").InvokableRun(ctx, `{"severity":"critical"}`)
	if err != nil {
		t.Fatal(err)
	}
	var out Output
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	if out.Status != "ok" || len(out.EvidenceIDs) != 1 || !strings.Contains(out.Summary, "DiskFull") {
		t.Fatalf("返回给模型的结果不对：%+v", out)
	}

	// 工具失败要如实记成 error，而不是当成正常。
	if _, err := findTool(t, ts, "mcp_monitor-mcp__failing_query").InvokableRun(ctx, `{}`); err != nil {
		t.Fatal(err)
	}

	items := recorder.All()
	if len(items) != 2 {
		t.Fatalf("应记录 2 条证据，得到 %d", len(items))
	}
	ok, failed := items[0], items[1]
	if ok.Kind != evidence.KindMCP || ok.Target != "demo/dev/monitor-mcp" ||
		!strings.Contains(ok.Query, `get_alerts {"severity":"critical"}`) || ok.Detail == "" {
		t.Fatalf("成功调用的证据不对：%+v", ok)
	}
	if failed.Status != evidence.StatusError || !strings.Contains(failed.Error, "数据源超时") {
		t.Fatalf("失败调用应记为 error 并保留原因：%+v", failed)
	}
}

func TestModelToolNameIsSafeAndShort(t *testing.T) {
	name := modelToolName("grafana.prod", strings.Repeat("very_long_tool_name_", 5))
	if len(name) > 64 || strings.Contains(name, ".") {
		t.Fatalf("工具名应只含安全字符且不超过 64 个字符：%q", name)
	}
}

func TestEvidenceLinkOnlyPointsToRegisteredMiddleware(t *testing.T) {
	grafana := &inventory.Middleware{Name: "Grafana", URL: "http://127.0.0.1:3000", BrowserURL: "http://192.0.2.10:3000/"}
	cases := []struct{ name, text, want string }{
		{"后端地址换成给人用的地址", `{"url":"http://127.0.0.1:3000/d/abc/host?orgId=1&from=now-1h"}`,
			"http://192.0.2.10:3000/d/abc/host?orgId=1&from=now-1h"},
		{"相对路径拼上浏览器地址", `[{"uid":"abc","url":"/d/abc/vm-01"}]`, "http://192.0.2.10:3000/d/abc/vm-01"},
		{"其它网站的地址一律忽略", `see http://evil.example/phish and http://127.0.0.1:30001/x`, "http://192.0.2.10:3000"},
		{"什么都没有时链接到首页", `{"title":"vm-01"}`, "http://192.0.2.10:3000"},
	}
	for _, c := range cases {
		link, label := evidenceLink(grafana, c.text)
		if link != c.want || label == "" {
			t.Errorf("%s：得到 %q（%s），期望 %q", c.name, link, label, c.want)
		}
	}
}

// fakeSwitches 是测试用的开关：列出来的就是停用的。
type fakeSwitches struct {
	builtins, servers, mcpTools map[string]bool
}

func (f fakeSwitches) BuiltinDisabled(name string) bool { return f.builtins[name] }
func (f fakeSwitches) ServerDisabled(id string) bool    { return f.servers[id] }
func (f fakeSwitches) MCPToolDisabled(id, tool string) bool {
	return f.servers[id] || f.mcpTools[id+"/"+tool]
}

func TestSwitchesRemoveToolsFromModel(t *testing.T) {
	inv, _ := inventory.Parse([]byte(mcpTestInventory))
	fake := &mcptest.Fake{}
	manager := mcpclient.NewManager("test", fake.Dialer())
	t.Cleanup(manager.Close)
	scope := inventory.Scope{ProjectID: "demo", Environment: "dev"}
	build := func(sw Switches, skills []SkillDoc) *Toolset {
		ts, err := Build(context.Background(), Deps{Inventory: inv, MCP: manager},
			Turn{Scope: scope, Recorder: evidence.NewRecorder(), Switches: sw, Skills: skills})
		if err != nil {
			t.Fatal(err)
		}
		return ts
	}

	ts := build(fakeSwitches{
		builtins: map[string]bool{NameRunCommand: true},
		mcpTools: map[string]bool{"monitor-mcp/get_alerts": true},
	}, nil)
	if findTool(t, ts, NameRunCommand) != nil || findTool(t, ts, "mcp_monitor-mcp__get_alerts") != nil {
		t.Fatal("停用的工具不应交给模型")
	}
	if findTool(t, ts, "mcp_monitor-mcp__failing_query") == nil || findTool(t, ts, NameQueryPrometheus) == nil {
		t.Fatal("没停用的工具应保留")
	}
	if findTool(t, ts, NameLoadSkill) != nil {
		t.Fatal("没有技能时不应提供 load_skill")
	}
	if len(ts.Disabled) != 2 {
		t.Fatalf("应记下 2 个停用的工具写进提示词，得到 %v", ts.Disabled)
	}

	ts = build(fakeSwitches{servers: map[string]bool{"monitor-mcp": true}}, nil)
	if findTool(t, ts, "mcp_monitor-mcp__failing_query") != nil ||
		len(ts.Unavailable) != 1 || !strings.Contains(ts.Unavailable[0], "已在资源管理里停用") {
		t.Fatalf("整个接入停用时不连接、不提供工具，并说明原因，得到 %v", ts.Unavailable)
	}
}

func TestLoadSkillOnlyLoadsCandidates(t *testing.T) {
	inv, _ := inventory.Parse([]byte(mcpTestInventory))
	recorder := evidence.NewRecorder()
	ts, err := Build(context.Background(), Deps{Inventory: inv}, Turn{
		Scope: inventory.Scope{ProjectID: "demo", Environment: "dev"}, Recorder: recorder,
		Skills: []SkillDoc{{ID: 3, Name: "磁盘排查", Description: "磁盘满", Content: "先看 df -h"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	load := findTool(t, ts, NameLoadSkill)
	raw, _ := load.InvokableRun(context.Background(), `{"name":"不存在"}`)
	if !strings.Contains(raw, `"status":"error"`) || len(recorder.Skills()) != 0 {
		t.Fatalf("不在候选里的技能不能加载：%s", raw)
	}
	raw, _ = load.InvokableRun(context.Background(), `{"name":"磁盘排查"}`)
	if !strings.Contains(raw, "先看 df -h") {
		t.Fatalf("应返回技能全文：%s", raw)
	}
	if got := recorder.Skills(); len(got) != 1 || got[0].How != evidence.SkillFromAuto || len(recorder.All()) != 0 {
		t.Fatalf("应记进用到的技能，且不产生证据：%+v", got)
	}
}

// MCP 结果里的密码、令牌交给模型和页面之前先打码；长数字（字节数）不当手机号打码。
func TestMCPResultIsMasked(t *testing.T) {
	ts, recorder, _ := buildMCPTestToolset(t)
	raw, err := findTool(t, ts, "mcp_monitor-mcp__get_alerts").InvokableRun(context.Background(), `{"severity":"with-secret"}`)
	if err != nil {
		t.Fatal(err)
	}
	item := recorder.All()[0]
	for _, text := range []string{raw, item.Detail, item.Summary} {
		if strings.Contains(text, "Sup3rSecret9") || strings.Contains(text, "Hunter2xyz") {
			t.Fatalf("结果里的密码应该打码：%s", text)
		}
	}
	if !strings.Contains(item.Detail, "15234567890") {
		t.Fatalf("字节数不应被当成手机号打码：%s", item.Detail)
	}
	if !strings.Contains(raw, "已把结果里 2 处密码、令牌等打码") {
		t.Fatalf("应告诉模型结果打过码：%s", raw)
	}
}
