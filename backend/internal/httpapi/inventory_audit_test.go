package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

// 新增、修改、删除本机运行的（stdio）MCP 服务，各记一条操作日志，写明命令和参数；
// 环境变量只记名字不记值，通用的“修改资源登记”那条也照样记。
func TestInventoryAuditsStdioMCP(t *testing.T) {
	env := newOnboardingEnv(t)
	add := `{"op":"add","kind":"mcp_server","project_id":"default","environment":"default","item":{
		"id":"grafana-mcp","name":"Grafana","transport":"stdio","command":"/opt/mcp/mcp-grafana","args":["--disable-write"],
		"env":{"GRAFANA_URL":"http://grafana.internal:3000"},"allowed_tools":["search_dashboards"]}}`
	if code, out := callAs(t, env.router, env.rootToken, http.MethodPost, "/api/v1/inventory/changes", add); code != http.StatusOK {
		t.Fatalf("新增 stdio MCP：%d %v", code, out)
	}
	update := strings.Replace(strings.Replace(add, `"op":"add"`, `"op":"update","id":"grafana-mcp"`, 1), `"--disable-write"`, `"--debug"`, 1)
	if code, out := callAs(t, env.router, env.rootToken, http.MethodPost, "/api/v1/inventory/changes", update); code != http.StatusOK {
		t.Fatalf("修改 stdio MCP：%d %v", code, out)
	}
	del := `{"op":"delete","kind":"mcp_server","project_id":"default","environment":"default","id":"grafana-mcp"}`
	if code, out := callAs(t, env.router, env.rootToken, http.MethodPost, "/api/v1/inventory/changes", del); code != http.StatusOK {
		t.Fatalf("删除 stdio MCP：%d %v", code, out)
	}

	_, out := callAs(t, env.router, env.rootToken, http.MethodGet, "/api/v1/audit-logs", "")
	var actions, summaries []string
	for _, l := range out["logs"].([]any) {
		entry := l.(map[string]any)
		actions = append(actions, entry["action"].(string))
		summaries = append(summaries, entry["summary"].(string))
		if strings.HasPrefix(entry["action"].(string), "mcp.stdio.") {
			detail, _ := entry["detail"].(map[string]any)
			if detail == nil || strings.Contains(strings.Join(summaries, " "), "grafana.internal") {
				t.Fatalf("环境变量的值不能进操作日志：%v", entry)
			}
		}
	}
	joined := strings.Join(actions, ",")
	for _, want := range []string{"mcp.stdio.create", "mcp.stdio.update", "mcp.stdio.delete", "inventory.changes.create"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("操作日志里应该有 %s：%s", want, joined)
		}
	}
	all := strings.Join(summaries, "\n")
	if !strings.Contains(all, "/opt/mcp/mcp-grafana --debug") || !strings.Contains(all, "/opt/mcp/mcp-grafana --disable-write") {
		t.Fatalf("操作日志要写明命令和参数：\n%s", all)
	}
}
