package capability

import (
	"context"
	"errors"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

const testInventory = `{
  "version": 1,
  "projects": [{"id": "demo", "name": "演示项目", "environments": [{
    "id": "dev", "name": "开发环境", "timezone": "Asia/Tokyo", "hosts": [], "middlewares": [],
    "mcp_servers": [{"id": "grafana-mcp", "name": "Grafana", "transport": "stdio", "command": "/bin/fake",
      "allowed_tools": ["search_dashboards", "query_loki_logs"]}]
  }]}]
}`

func newTestService(t *testing.T) (*Service, inventory.Scope) {
	t.Helper()
	inv, err := inventory.Parse([]byte(testInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	return NewService(db, inv), inventory.Scope{ProjectID: "demo", Environment: "dev"}
}

func TestApplyOnlyTightens(t *testing.T) {
	svc, scope := newTestService(t)
	ctx := context.Background()

	bad := map[string]Change{
		"基础工具不能停用":            {Kind: KindBuiltinTool, Target: tools.NameListResources},
		"没有的内置工具":             {Kind: KindBuiltinTool, Target: "rm_rf"},
		"没登记的 MCP 接入":         {Kind: KindMCPServer, Target: "cloudwatch"},
		"allowed_tools 以外的工具": {Kind: KindMCPTool, Target: "grafana-mcp/update_dashboard", Enabled: true},
		"不认识的种类":              {Kind: "anything", Target: "x"},
	}
	for name, c := range bad {
		if err := svc.Apply(ctx, scope, c); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s：应拒绝，得到 %v", name, err)
		}
	}

	steps := []Change{
		{Kind: KindBuiltinTool, Target: tools.NameRunCommand, Operator: "张三"},
		{Kind: KindBuiltinTool, Target: tools.NameRunCommand}, // 重复停用不报错
		{Kind: KindMCPTool, Target: MCPToolTarget("grafana-mcp", "query_loki_logs")},
	}
	for _, c := range steps {
		if err := svc.Apply(ctx, scope, c); err != nil {
			t.Fatal(err)
		}
	}
	set, err := svc.Load(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	if !set.BuiltinDisabled(tools.NameRunCommand) || set.BuiltinDisabled(tools.NameQueryPrometheus) {
		t.Fatal("只读命令应停用，Prometheus 不受影响")
	}
	if !set.MCPToolDisabled("grafana-mcp", "query_loki_logs") || set.MCPToolDisabled("grafana-mcp", "search_dashboards") {
		t.Fatal("只停用了 query_loki_logs")
	}

	// 停用整个接入：里面所有工具都算停用；重新启用后恢复。
	_ = svc.Apply(ctx, scope, Change{Kind: KindMCPServer, Target: "grafana-mcp"})
	set, _ = svc.Load(ctx, scope)
	if !set.MCPToolDisabled("grafana-mcp", "search_dashboards") {
		t.Fatal("接入停用后，里面的工具都应停用")
	}
	_ = svc.Apply(ctx, scope, Change{Kind: KindMCPServer, Target: "grafana-mcp", Enabled: true})
	_ = svc.Apply(ctx, scope, Change{Kind: KindBuiltinTool, Target: tools.NameRunCommand, Enabled: true})
	set, _ = svc.Load(ctx, scope)
	if set.ServerDisabled("grafana-mcp") || set.BuiltinDisabled(tools.NameRunCommand) {
		t.Fatal("重新启用后应恢复")
	}

	// 别的环境不受影响。
	other, _ := svc.Load(ctx, inventory.Scope{ProjectID: "demo", Environment: "prod"})
	if other.MCPToolDisabled("grafana-mcp", "query_loki_logs") {
		t.Fatal("开关只对所在环境生效")
	}
}

func TestOverviewListsBuiltinsAndAllowedTools(t *testing.T) {
	svc, scope := newTestService(t)
	ctx := context.Background()
	_ = svc.Apply(ctx, scope, Change{Kind: KindMCPTool, Target: MCPToolTarget("grafana-mcp", "query_loki_logs")})

	o, err := svc.Overview(ctx, scope, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Builtins) != 5 || !o.Builtins[0].Locked || !o.Builtins[0].Enabled {
		t.Fatalf("应列出 5 个内置工具，资源登记查看是锁定的：%+v", o.Builtins)
	}
	if len(o.MCPServers) != 1 || o.MCPServers[0].Access != "只读" || len(o.MCPServers[0].Tools) != 2 {
		t.Fatalf("MCP 接入应列出 allowed_tools：%+v", o.MCPServers)
	}
	if o.MCPServers[0].Tools[0].Enabled != true || o.MCPServers[0].Tools[1].Enabled != false {
		t.Fatalf("工具开关状态不对：%+v", o.MCPServers[0].Tools)
	}
}
