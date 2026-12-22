package httpapi

import (
	"net/http"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient"
	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient/mcptest"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 资源管理页“连接并列出工具”：登记有问题时先列出问题不试连；能连上时返回全部工具和默认勾选建议。
func TestProbeMCPEndpoint(t *testing.T) {
	inv, err := inventory.Parse([]byte(webhookInventory))
	if err != nil {
		t.Fatal(err)
	}
	fake := &mcptest.Fake{}
	manager := mcpclient.NewManager("test", fake.Dialer())
	defer manager.Close()
	router := NewRouter(&Handlers{Inventory: inv, MCP: manager})

	code, out := call(t, router, http.MethodPost, "/api/v1/mcp/probe",
		`{"server":{"id":"m","name":"监控","transport":"stdio","command":"relative/path"}}`)
	if code != http.StatusBadRequest || len(out["problems"].([]any)) != 1 {
		t.Fatalf("命令不是绝对路径应该 400 并列出问题：%d %v", code, out)
	}
	code, out = call(t, router, http.MethodPost, "/api/v1/mcp/probe",
		`{"server":{"id":"m","name":"监控","transport":"stdio","command":"/bin/fake"}}`)
	if code != http.StatusOK {
		t.Fatalf("试连：%d %v", code, out)
	}
	tools := out["tools"].([]any)
	suggested := map[string]bool{}
	for _, item := range tools {
		tool := item.(map[string]any)
		suggested[tool["name"].(string)] = tool["suggested"] == true
	}
	if len(tools) != 3 || !suggested["get_alerts"] || !suggested["failing_query"] || suggested["delete_dashboard"] {
		t.Fatalf("应列出全部工具，只建议勾选标了只读的（删除看板标了破坏性，不勾）：%v", tools)
	}
	if fake.Deleted.Load() != 0 {
		t.Fatal("试连不应调用任何工具")
	}
}
