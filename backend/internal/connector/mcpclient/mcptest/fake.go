// Package mcptest 提供一个在内存里运行的假 MCP 服务，供测试使用（不启动任何程序、不联网）。
//
// 假服务模拟一个“监控系统”的 MCP，提供三个工具：
//
//	get_alerts        只读：返回当前告警（正常工具）（severity=with-secret 时结果里带密码，测打码；severity=long 时返回 1 万字，测截断）
//	failing_query     只读：总是返回工具错误（IsError）
//	delete_dashboard  写操作：用来验证没登记允许的工具 Agent 看不到、也调不了
package mcptest

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// Fake 是假 MCP 服务。Deleted 记录 delete_dashboard 被调用的次数（应始终为 0）。
type Fake struct {
	Deleted atomic.Int32
}

// Dialer 返回一个拨号函数：每次连接都新建一对内存管道，一端接假服务，一端交给客户端。
func (f *Fake) Dialer() func(inventory.MCPServer) (mcp.Transport, error) {
	return func(inventory.MCPServer) (mcp.Transport, error) {
		serverSide, clientSide := mcp.NewInMemoryTransports()
		server := f.newServer()
		if _, err := server.Connect(context.Background(), serverSide, nil); err != nil {
			return nil, err
		}
		return clientSide, nil
	}
}

func (f *Fake) newServer() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "fake-monitoring", Version: "test"}, nil)
	objectSchema := json.RawMessage(`{"type":"object","properties":{"severity":{"type":"string","description":"告警级别"}}}`)

	server.AddTool(&mcp.Tool{Name: "get_alerts", Description: "列出当前告警", InputSchema: objectSchema},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args struct {
				Severity string `json:"severity"`
			}
			_ = json.Unmarshal(req.Params.Arguments, &args)
			text := "当前有 2 条告警：HighCPU（web-01）、DiskFull（db-01）"
			if args.Severity == "critical" {
				text = "当前有 1 条 critical 告警：DiskFull（db-01）"
			}
			if args.Severity == "with-secret" { // 项目方的服务把配置原样返回（测打码用）
				text = "数据源 mysql://report:Sup3rSecret9@db-01:3306/app，password: Hunter2xyz，已发送 15234567890 字节"
			}
			if args.Severity == "long" { // 整份 YAML 那样的长结果（测交给模型时的截断）
				text = strings.Repeat("告警详情", 2500)
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
		})

	server.AddTool(&mcp.Tool{Name: "failing_query", Description: "总是失败", InputSchema: objectSchema},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "数据源超时"}}}, nil
		})

	server.AddTool(&mcp.Tool{Name: "delete_dashboard", Description: "删除看板（写操作）", InputSchema: objectSchema},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			f.Deleted.Add(1)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "已删除"}}}, nil
		})
	return server
}
