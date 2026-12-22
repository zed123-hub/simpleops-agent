package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient"
	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient/mcptest"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

const (
	getAlerts    = "mcp_monitor-mcp__get_alerts"
	failingQuery = "mcp_monitor-mcp__failing_query"
)

// buildCatalogToolset 用假 MCP 服务（两个工具：get_alerts、failing_query）组装一轮的工具，可以带技能。
func buildCatalogToolset(t *testing.T, turn Turn) *Toolset {
	t.Helper()
	inv, err := inventory.Parse([]byte(mcpTestInventory))
	if err != nil {
		t.Fatal(err)
	}
	manager := mcpclient.NewManager("test", (&mcptest.Fake{}).Dialer())
	t.Cleanup(manager.Close)
	turn.Scope = inventory.Scope{ProjectID: "demo", Environment: "dev"}
	turn.Recorder = evidence.NewRecorder()
	ts, err := Build(context.Background(), Deps{Inventory: inv, MCP: manager}, turn)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

func hasTool(ts *Toolset, name string) bool {
	for _, t := range ts.Tools {
		if info, _ := t.Info(context.Background()); info != nil && info.Name == name {
			return true
		}
	}
	return false
}

// MCP 工具不多时不启用目录；超过设置的数量时，预选的照常带完整说明，其余进目录，加上 load_tools。
func TestUseCatalogSplitsTools(t *testing.T) {
	ts := buildCatalogToolset(t, Turn{})
	if ts.UseCatalog(0, nil) || ts.UseCatalog(2, nil) || ts.CatalogActive() || !ts.Sent(failingQuery) {
		t.Fatal("over 为 0 或 MCP 工具不超过 over 个时不该启用目录")
	}
	// 预选写 MCP 服务里的原名也认
	if !ts.UseCatalog(1, []evidence.ToolUse{{Name: "get_alerts", How: evidence.ToolFromLearned, Why: "同类告警以前的调查引用过 2 次"}}) {
		t.Fatal("超过 over 个时应启用目录")
	}
	if !ts.Sent(getAlerts) || ts.Sent(failingQuery) || !ts.Sent(NameListResources) {
		t.Fatal("预选的和内置工具带完整说明，其余只在目录里")
	}
	if len(ts.Preloaded) != 1 || ts.Preloaded[0].Name != getAlerts || ts.Preloaded[0].Label != "监控 MCP：get_alerts" {
		t.Fatalf("预选应换成完整名字并带显示名：%+v", ts.Preloaded)
	}
	if len(ts.Catalog) != 1 || ts.Catalog[0].Server != "监控 MCP" || len(ts.Catalog[0].Tools) != 1 ||
		ts.Catalog[0].Tools[0] != (CatalogEntry{Name: failingQuery, Brief: "总是失败"}) {
		t.Fatalf("目录应按接入分组、写 MCP 自己的说明：%+v", ts.Catalog)
	}
	if !hasTool(ts, NameLoadTools) || ts.Label(NameLoadTools) != "加载工具说明" {
		t.Fatal("启用目录时应提供 load_tools")
	}
	if ts.UseCatalog(1, nil) {
		t.Fatal("只能启用一次")
	}
}

func runLoadTools(t *testing.T, ts *Toolset, args string) Output {
	t.Helper()
	raw, err := findTool(t, ts, NameLoadTools).InvokableRun(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	var out Output
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// load_tools 把目录里的工具标成已加载；本来就带着的、不认识的名字分别说清楚。
func TestLoadTools(t *testing.T) {
	ts := buildCatalogToolset(t, Turn{})
	ts.UseCatalog(1, []evidence.ToolUse{{Name: getAlerts}})

	out := runLoadTools(t, ts, `{"names":["nope"]}`)
	if out.Status != "error" || !strings.Contains(out.Summary, "nope") || ts.Sent(failingQuery) {
		t.Fatalf("不认识的名字不加载任何工具：%+v", out)
	}
	// 模型有时把几个名字写成一个逗号分隔的字符串
	out = runLoadTools(t, ts, `{"names":"failing_query, get_alerts"}`)
	if out.Status != "ok" || !ts.Sent(failingQuery) || !strings.Contains(out.Summary, "已加载 1 个工具") {
		t.Fatalf("应加载 failing_query：%+v", out)
	}
	if got := ts.Loaded(); len(got) != 1 || got[0] != failingQuery {
		t.Fatalf("应记下加载了哪些：%v", got)
	}
	out = runLoadTools(t, ts, `{"names":["`+failingQuery+`"]}`)
	if out.Status != "ok" || !strings.Contains(out.Summary, "本来就带着") {
		t.Fatalf("已经加载的再加载一次说本来就带着：%+v", out)
	}
	uses := ts.ToolUses()
	if len(uses) != 2 || uses[1] != (evidence.ToolUse{Name: failingQuery, Label: "监控 MCP：failing_query", How: evidence.ToolFromLoaded}) {
		t.Fatalf("来源里应列出预选的和加载的：%+v", uses)
	}
}

// 技能正文里提到的工具：固定加载的技能开头就带上，load_skill 加载的技能加载时一起加载。
func TestSkillsMentionTools(t *testing.T) {
	pinned := SkillDoc{ID: 1, Name: "告警排查", Content: "1. 先用 failing_query 看数据源有没有超时"}
	ts := buildCatalogToolset(t, Turn{Pinned: []SkillDoc{pinned}})
	ts.UseCatalog(1, nil)
	if !ts.Sent(failingQuery) || ts.Sent(getAlerts) {
		t.Fatal("固定加载的技能里提到的工具应开头就带上")
	}
	if p := ts.Preloaded; len(p) != 1 || p[0].How != evidence.ToolFromSkill || p[0].Why != "技能「告警排查」" {
		t.Fatalf("应写明是哪个技能提到的：%+v", p)
	}

	candidate := SkillDoc{ID: 2, Name: "看告警", Description: "告警很多时", Content: "调用 mcp_monitor-mcp__get_alerts 列出告警"}
	ts = buildCatalogToolset(t, Turn{Skills: []SkillDoc{candidate}})
	ts.UseCatalog(1, []evidence.ToolUse{{Name: failingQuery}})
	raw, err := findTool(t, ts, NameLoadSkill).InvokableRun(context.Background(), `{"name":"看告警"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !ts.Sent(getAlerts) || !strings.Contains(raw, "技能里提到的工具已一起加载") {
		t.Fatalf("加载技能时应一起加载正文里提到的工具：%s", raw)
	}
}

func TestMentionedNeedsWholeWord(t *testing.T) {
	ts := buildCatalogToolset(t, Turn{})
	ts.UseCatalog(1, nil)
	cases := map[string]int{
		"用 failing_query 查":               1,
		"用 failing_query_v2 查":            0, // 只是前缀
		"（mcp_monitor-mcp__get_alerts）":   1,
		"get_alerts 和 failing_query 都看一下": 2,
		"没有提到工具":                          0,
	}
	for text, want := range cases {
		if got := ts.Mentioned(text); len(got) != want {
			t.Errorf("%q：应认出 %d 个，得到 %v", text, want, got)
		}
	}
}

func TestBriefOf(t *testing.T) {
	cases := []struct{ desc, title, want string }{
		{"List dashboards. Supports filters by tag.", "列出看板", "List dashboards"},
		{"列出告警。可以按级别过滤", "", "列出告警"},
		{"Get the v1.2 config", "", "Get the v1.2 config"},
		{"", "列出看板", "列出看板"},
	}
	for _, c := range cases {
		if got := briefOf(c.desc, c.title); got != c.want {
			t.Errorf("briefOf(%q)：应为 %q，得到 %q", c.desc, c.want, got)
		}
	}
}
