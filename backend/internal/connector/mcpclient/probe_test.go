package mcpclient

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient/mcptest"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 试连列出全部工具（不按 allowed_tools 过滤），不进连接缓存；假服务标了注解，按标注给建议。
func TestProbeListsAllToolsAndFollowsAnnotations(t *testing.T) {
	fake := &mcptest.Fake{}
	m := NewManager("test", fake.Dialer())
	defer m.Close()

	server := inventory.MCPServer{ID: "monitor-mcp", Name: "监控 MCP", Transport: inventory.MCPTransportStdio, Command: "/bin/fake"}
	probed, err := m.Probe(context.Background(), server)
	if err != nil {
		t.Fatalf("试连失败：%v", err)
	}
	if !probed.Annotated || probed.Server != "fake-monitoring test" {
		t.Fatalf("假服务做了标注、名字应为 fake-monitoring test：%+v", probed)
	}
	hints := map[string]string{}
	suggested := map[string]bool{}
	titles := map[string]string{}
	for _, tool := range probed.Tools {
		hints[tool.Name], suggested[tool.Name], titles[tool.Name] = tool.Hint, tool.Suggested, tool.Title
	}
	if len(hints) != 3 || hints["get_alerts"] != "read_only" || !suggested["get_alerts"] ||
		hints["failing_query"] != "read_only" || !suggested["failing_query"] ||
		hints["delete_dashboard"] != "destructive" || suggested["delete_dashboard"] {
		t.Fatalf("应列出全部 3 个工具，建议勾选两个只读的，删除看板标破坏性：%v %v", hints, suggested)
	}
	if titles["delete_dashboard"] != "删除看板" {
		t.Fatalf("标注里的标题应该带上：%v", titles)
	}
	if len(m.sessions) != 0 {
		t.Fatal("试连不应留在连接缓存里")
	}
}

// 服务完全没有标注时，按名字猜只读（get_ 开头的勾上），其余按会改东西处理。
func TestClassifyGuessesByNameWithoutAnnotations(t *testing.T) {
	probed := Classify([]*mcp.Tool{{Name: "get_alerts"}, {Name: "failing_query"}, {Name: "delete_dashboard"}})
	if probed.Annotated {
		t.Fatal("没有任何标注，不应认为服务做了标注")
	}
	want := map[string]string{"get_alerts": "name_read", "failing_query": "name_other", "delete_dashboard": "name_other"}
	for _, tool := range probed.Tools {
		if tool.Hint != want[tool.Name] || tool.Suggested != (tool.Name == "get_alerts") {
			t.Fatalf("%s 的建议不对：%+v", tool.Name, tool)
		}
	}
}

// 服务标了只读时按标注走：标了只读的勾，没标的按会改东西处理（哪怕名字像只读），标了破坏性的单独提示。
func TestClassifyFollowsAnnotations(t *testing.T) {
	yes := true
	tools := []*mcp.Tool{
		{Name: "get_file_contents", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, Title: "读取文件"}},
		{Name: "list_secrets"}, // 名字像只读，但服务认真标注了却没标只读
		{Name: "create_issue", Annotations: &mcp.ToolAnnotations{}},
		{Name: "delete_file", Annotations: &mcp.ToolAnnotations{DestructiveHint: &yes}},
	}
	probed := Classify(tools)
	if !probed.Annotated {
		t.Fatal("有工具标了只读，应认为服务做了标注")
	}
	want := map[string]string{"get_file_contents": "read_only", "list_secrets": "modifies", "create_issue": "modifies", "delete_file": "destructive"}
	for _, tool := range probed.Tools {
		if tool.Hint != want[tool.Name] || tool.Suggested != (tool.Name == "get_file_contents") {
			t.Fatalf("%s 的建议不对：%+v", tool.Name, tool)
		}
	}
	if probed.Tools[0].Title != "读取文件" {
		t.Fatalf("标注里的标题应该带上：%+v", probed.Tools[0])
	}
}

func TestLooksReadOnly(t *testing.T) {
	for name, want := range map[string]bool{
		"get_file_contents": true, "listCommits": true, "search": true, "search_code": true, "query-graph": true,
		"create_issue": false, "merge_pull_request": false, "getaway": false, "run_pipeline": false, "": false,
	} {
		if got := looksReadOnly(name); got != want {
			t.Errorf("looksReadOnly(%q) = %v，应为 %v", name, got, want)
		}
	}
}

// secret_headers 写成 "Bearer <引用>" 时，请求头是 "Bearer " + 凭据内容。
func TestRequestHeadersBearerPrefix(t *testing.T) {
	t.Setenv("SIMPLEOPS_TEST_MCP_TOKEN", "tok-123")
	headers, err := requestHeaders(inventory.MCPServer{SecretHeaders: map[string]string{
		"Authorization": "Bearer env:SIMPLEOPS_TEST_MCP_TOKEN", "Private-Token": "env:SIMPLEOPS_TEST_MCP_TOKEN"}})
	if err != nil {
		t.Fatal(err)
	}
	if headers.Get("Authorization") != "Bearer tok-123" || headers.Get("Private-Token") != "tok-123" {
		t.Fatalf("请求头不对：%v", headers)
	}
}
