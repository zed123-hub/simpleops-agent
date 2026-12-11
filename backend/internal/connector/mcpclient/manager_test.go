package mcpclient

import (
	"context"
	"errors"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient/mcptest"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

func testServer() inventory.MCPServer {
	return inventory.MCPServer{
		ID: "monitor-mcp", Name: "监控 MCP", Transport: inventory.MCPTransportStdio, Command: "/bin/fake",
		AllowedTools: []string{"get_alerts", "failing_query", "not_exist"},
	}
}

func TestToolsAreFilteredByAllowList(t *testing.T) {
	fake := &mcptest.Fake{}
	m := NewManager("test", fake.Dialer())
	defer m.Close()

	tools, missing, err := m.Tools(context.Background(), "demo/dev/monitor-mcp", testServer())
	if err != nil {
		t.Fatalf("连接假 MCP 服务失败: %v", err)
	}
	names := map[string]bool{}
	for _, tool := range tools {
		names[tool.Name] = true
	}
	if !names["get_alerts"] || !names["failing_query"] || names["delete_dashboard"] {
		t.Fatalf("只应看到允许的工具，得到 %v", names)
	}
	if len(missing) != 1 || missing[0] != "not_exist" {
		t.Fatalf("应报告登记了但服务端没有的工具，得到 %v", missing)
	}
}

func TestCallRejectsToolsNotAllowed(t *testing.T) {
	fake := &mcptest.Fake{}
	m := NewManager("test", fake.Dialer())
	defer m.Close()

	_, err := m.Call(context.Background(), "demo/dev/monitor-mcp", testServer(), "delete_dashboard", nil)
	if !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("调用没允许的工具应被拒绝，得到 %v", err)
	}
	if fake.Deleted.Load() != 0 {
		t.Fatal("被拒绝的调用不应发到 MCP 服务")
	}

	result, err := m.Call(context.Background(), "demo/dev/monitor-mcp", testServer(), "get_alerts",
		map[string]any{"severity": "critical"})
	if err != nil || result.IsError || len(result.Content) == 0 {
		t.Fatalf("允许的工具应能正常调用，得到 %+v %v", result, err)
	}
}

func TestChildEnvDoesNotLeakAgentSecrets(t *testing.T) {
	t.Setenv("SIMPLEOPS_MODEL_API_KEY", "sk-should-not-leak")
	t.Setenv("MCP_TEST_TOKEN", "token-from-ref")
	server := testServer()
	server.Env = map[string]string{"GRAFANA_URL": "http://127.0.0.1:3000"}
	server.SecretEnv = map[string]string{"GRAFANA_SERVICE_ACCOUNT_TOKEN": "env:MCP_TEST_TOKEN"}

	env, err := childEnv(server)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, kv := range env {
		got[kv] = true
		if kv == "SIMPLEOPS_MODEL_API_KEY=sk-should-not-leak" {
			t.Fatal("Agent 自己的模型 Key 不应传给 MCP 程序")
		}
	}
	if !got["GRAFANA_URL=http://127.0.0.1:3000"] || !got["GRAFANA_SERVICE_ACCOUNT_TOKEN=token-from-ref"] {
		t.Fatalf("登记的变量应传给 MCP 程序，得到 %v", env)
	}
}
