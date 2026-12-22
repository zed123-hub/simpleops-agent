package agent

import (
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/prompts/prompttest"
)

// 提示词快照：各种环境和工具组合下拼出的系统提示词，逐字和 testdata/prompt-golden/ 比较。
// 改了 internal/prompts/agent 下的提示词后，用 -update-prompts 重新生成并检查 diff。
func TestInstructionGolden(t *testing.T) {
	project := &inventory.Project{ID: "demo", Name: "演示项目"}
	bare := &inventory.Environment{ID: "dev", Name: "开发环境", Timezone: "Asia/Tokyo"}
	scope := inventory.Scope{ProjectID: "demo", Environment: "dev"}
	now := time.Date(2026, 12, 9, 13, 4, 5, 0, time.UTC)

	full := &inventory.Environment{ID: "prod", Name: "生产环境", Timezone: "Asia/Tokyo",
		Description: "网店生产环境\n  两台 K8s 节点",
		Hosts: []inventory.Host{
			{ID: "web-01", Name: "网店前端", Roles: []string{"web", "k8s-worker"},
				PrometheusLabels: map[string]string{"job": "node", "instance": "10.0.0.1:9100"},
				LogLabels:        map[string]string{"host": "web-01"}},
			{ID: "db-01", Name: "数据库"},
		},
		Middlewares: []inventory.Middleware{
			{ID: "prom", Type: "prometheus", Name: "Prometheus"},
			{ID: "loki", Type: "loki", Name: "Loki"},
			{ID: "grafana", Type: "grafana", Name: "Grafana"},
			{ID: "grafana2", Type: "grafana", Name: "Grafana（有 MCP）"},
			{ID: "redis", Type: "redis", Name: "缓存"},
			{ID: "pg", Type: "postgresql", Name: "订单库"},
		},
		MCPServers: []inventory.MCPServer{
			{ID: "gmcp", Name: "Grafana MCP", Description: "看板和告警", MiddlewareID: "grafana2"},
			{ID: "pgmcp", Name: "PG 只读", MiddlewareID: "pg"},
			{ID: "pgmcp2", Name: "PG 备用", MiddlewareID: "pg"},
			{ID: "pmcp", Name: "Prometheus MCP", MiddlewareID: "prom"},
		},
	}
	fullProject := &inventory.Project{ID: "shop", Name: "网店", Description: "演示用网店\n多行说明"}
	fullScope := inventory.Scope{ProjectID: "shop", Environment: "prod"}
	stg := inventory.ScopeSummary{Scope: inventory.Scope{ProjectID: "shop", Environment: "stg"}, EnvironmentName: "预发环境", Description: "上线前验证\n第二行"}
	dev := inventory.ScopeSummary{Scope: inventory.Scope{ProjectID: "shop", Environment: "dev"}, EnvironmentName: "开发环境"}
	sec := inventory.ScopeSummary{Scope: inventory.Scope{ProjectID: "shop", Environment: "sec"}, EnvironmentName: "安全环境"}
	allTools := &tools.Toolset{Knowledge: true, ProductDocs: true, VendorDocs: true, Logs: true, Compare: true,
		OtherEnvs: []inventory.ScopeSummary{stg, dev}, Isolated: []inventory.ScopeSummary{sec},
		Unavailable: []string{"gmcp：连不上（超时）"}, Disabled: []string{"主机只读命令", "Grafana MCP：查看板"}}

	cases := []struct {
		name    string
		project *inventory.Project
		env     *inventory.Environment
		scope   inventory.Scope
		ts      *tools.Toolset
		lang    AnswerLanguage
	}{
		{"instruction-bare", project, bare, scope, &tools.Toolset{}, AnswerLanguage{}},
		{"instruction-bare-knowledge", project, bare, scope, &tools.Toolset{Knowledge: true}, AnswerLanguage{}},
		{"instruction-full-follow-zh", fullProject, full, fullScope, allTools, AnswerLanguage{FollowQuestion: true}},
		{"instruction-full-follow-en", fullProject, full, fullScope, allTools, AnswerLanguage{Language: "en-US", FollowQuestion: true}},
		{"instruction-full-en-noknowledge", fullProject, full, fullScope,
			&tools.Toolset{Logs: true, OtherEnvs: []inventory.ScopeSummary{stg}}, AnswerLanguage{Language: "en"}},
		{"instruction-unattended", fullProject, full, fullScope,
			&tools.Toolset{Knowledge: true, OtherEnvs: []inventory.ScopeSummary{stg}, Isolated: []inventory.ScopeSummary{sec}, CrossEnvOff: true}, AnswerLanguage{}},
		{"instruction-isolated-only", project, bare, scope,
			&tools.Toolset{Isolated: []inventory.ScopeSummary{sec}, ProductDocs: true}, AnswerLanguage{}},
		{"instruction-catalog", project, bare, scope, &tools.Toolset{
			Preloaded: []evidence.ToolUse{{Name: "mcp_k8s__pods_get"}},
			Catalog: []tools.CatalogGroup{
				{Server: "Kubernetes", ServerID: "k8s", Tools: []tools.CatalogEntry{
					{Name: "mcp_k8s__pods_log", Brief: "Get the logs of a Kubernetes Pod"},
					{Name: "mcp_k8s__events_list", Brief: "List Kubernetes events"}}},
				{Server: "Grafana", ServerID: "gmcp", Tools: []tools.CatalogEntry{
					{Name: "mcp_gmcp__search_dashboards", Brief: "Search for dashboards"}}},
			}}, AnswerLanguage{}},
		{"instruction-badtz", project, &inventory.Environment{ID: "dev", Name: "开发环境", Timezone: "UTC"}, scope,
			&tools.Toolset{VendorDocs: true, Knowledge: true}, AnswerLanguage{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prompttest.Golden(t, c.name, buildInstruction(c.project, c.env, c.scope, c.ts, c.lang, now))
		})
	}

	// 整理阶段性答复那一步的精简系统提示词（不带工具，只看环境和语言）。
	answerCases := []struct {
		name    string
		project *inventory.Project
		env     *inventory.Environment
		scope   inventory.Scope
		lang    AnswerLanguage
	}{
		{"answer-instruction-bare", project, bare, scope, AnswerLanguage{}},
		{"answer-instruction-full-follow-en", fullProject, full, fullScope, AnswerLanguage{Language: "en-US", FollowQuestion: true}},
	}
	for _, c := range answerCases {
		t.Run(c.name, func(t *testing.T) {
			prompttest.Golden(t, c.name, buildAnswerInstruction(c.project, c.env, c.scope, c.lang, now))
		})
	}
}

// 步数上限、模型输出多次中断后让模型整理阶段性答复的提示，以及压缩后的工具结果。
func TestPartialPromptGolden(t *testing.T) {
	prompttest.Golden(t, "partial-empty", partialPrompt("本轮查询已经达到步数上限（20 轮）", nil, partialResultTokens))
	records := []toolRecord{
		{label: "查询 Prometheus", arguments: `{"promql":"up"}`, content: `{"status":"ok","summary":"3 个目标在线","evidence_ids":["E1"]}`},
		{label: "执行只读命令", arguments: `{"host_id":"web-01","command":"df -h"}`, content: `{"status":"ok","summary":"/ 使用 40%","evidence_ids":["E2"]}`},
	}
	prompttest.Golden(t, "partial-records", partialPrompt("模型输出多次中断", records, partialResultTokens))
	prompttest.Golden(t, "compacted-tool-result", compactToolResult(`{"status":"ok","summary":"3 个目标在线","evidence_ids":["E1","E2"]}`))
}
