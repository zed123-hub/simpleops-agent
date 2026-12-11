package capability

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 本文件生成“设定”页面上显示的工具清单：每个内置工具、每个 MCP 接入和它允许的工具，各自是开是关。

// BuiltinInfo 是一个内置工具的说明。
type BuiltinInfo struct {
	Name        string `json:"name"`
	Label       string `json:"label"`
	Description string `json:"description"`
	// Locked 为 true 表示这是基础工具，不能停用；LockedReason 说明原因。
	Locked       bool   `json:"locked"`
	LockedReason string `json:"locked_reason,omitempty"`
}

// builtins 是全部内置工具，顺序就是页面上的顺序。
var builtins = []BuiltinInfo{
	{
		Name: tools.NameListResources, Label: tools.BuiltinLabel(tools.NameListResources),
		Description: "查看本环境登记了哪些服务器、中间件和 MCP 接入（不含地址和账号）。",
		Locked:      true, LockedReason: "回答“有哪些机器”这类问题时要靠它留下来源",
	},
	{
		Name: tools.NameQueryPrometheus, Label: tools.BuiltinLabel(tools.NameQueryPrometheus),
		Description: "用 PromQL 查询本环境登记的 Prometheus，只调用查询接口。",
	},
	{
		Name: tools.NameQueryLogs, Label: tools.BuiltinLabel(tools.NameQueryLogs),
		Description: "按标签、关键字、级别和时间段查询本环境登记的日志系统（目前支持 Loki），只调用查询接口；" +
			"结果先打码、把相似的行归在一起再交给模型。环境里没登记日志来源时不提供。",
	},
	{
		Name: tools.NameRunCommand, Label: tools.BuiltinLabel(tools.NameRunCommand),
		Description: "经 SSH 在登记的服务器上执行白名单里的只读命令，例如 df、free、journalctl、kubectl get。",
	},
	{
		Name: tools.NameSearchKnowledge, Label: tools.BuiltinLabel(tools.NameSearchKnowledge),
		Description: "在知识库文档里检索相关片段。",
	},
	{
		Name: tools.NameReadSimpleOpsDocs, Label: tools.BuiltinLabel(tools.NameReadSimpleOpsDocs),
		Description: "查 SimpleOps 自己的官方使用手册（按程序版本联网取，上不了网时读安装包里的副本），" +
			"回答“某个功能在哪、怎么配置”这类问题。手册是产品说明，不是本环境的资料，不进知识库。",
	},
	{
		Name: tools.NameLookupVendorDocs, Label: tools.BuiltinLabel(tools.NameLookupVendorDocs),
		Description: "按环境里的实际版本，从软件官方来源（GitHub Releases、变更记录、发布说明页、OSV.dev 漏洞库）读发布说明和已知漏洞，" +
			"只发软件名和版本号。在“设定 › 联网资料”打开后才提供；无人值守的任务和自动调查要另外允许。",
	},
}

// builtinByName 按名字找内置工具。
func builtinByName(name string) (BuiltinInfo, bool) {
	for _, b := range builtins {
		if b.Name == name {
			return b, true
		}
	}
	return BuiltinInfo{}, false
}

// ToolLister 能列出 MCP 接入实际提供的工具（mcpclient.Manager 实现了它）。
// 只在页面上点“检查连接”时才用，平时显示资源登记里的 allowed_tools，不去连 MCP 服务。
type ToolLister interface {
	Tools(ctx context.Context, ref string, server inventory.MCPServer) ([]*mcp.Tool, []string, error)
}

// Overview 是页面上显示的工具清单。
type Overview struct {
	Builtins   []BuiltinView `json:"builtins"`
	MCPServers []ServerView  `json:"mcp_servers"`
}

// BuiltinView 是一个内置工具及其开关。
type BuiltinView struct {
	BuiltinInfo
	Enabled bool `json:"enabled"`
}

// ServerView 是一个 MCP 接入及其开关。
type ServerView struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Transport   string     `json:"transport"`
	Access      string     `json:"access"`
	Enabled     bool       `json:"enabled"`
	Tools       []ToolView `json:"tools"`
	// Probe 是“检查连接”的结果，没检查时为空。
	Probe *ProbeResult `json:"probe,omitempty"`
}

// ToolView 是 MCP 接入里的一个工具（来自 allowed_tools）及其开关。
type ToolView struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"` // 检查连接后才有
	Enabled     bool   `json:"enabled"`
}

// ProbeResult 是连接 MCP 服务的结果。
type ProbeResult struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	// Missing 是登记在 allowed_tools 里、但 MCP 服务并没有提供的工具（多半是名字写错了）。
	Missing []string `json:"missing,omitempty"`
}

// Overview 生成一个项目环境的工具清单。probe 为 true 时会连接每个 MCP 服务，取工具说明并检查连接。
func (s *Service) Overview(ctx context.Context, scope inventory.Scope, lister ToolLister, probe bool) (*Overview, error) {
	env, err := s.inventory.Environment(scope)
	if err != nil {
		return nil, err
	}
	set, err := s.Load(ctx, scope)
	if err != nil {
		return nil, err
	}

	out := &Overview{Builtins: []BuiltinView{}, MCPServers: []ServerView{}}
	hasLogs := false
	for _, mw := range env.Middlewares {
		hasLogs = hasLogs || mw.IsLogSource()
	}
	for _, b := range builtins {
		// 查询日志只在登记了日志来源时提供，没登记时页面上也不列出来（免得看成“有这个工具却查不到”）
		if b.Name == tools.NameQueryLogs && !hasLogs {
			continue
		}
		// 联网查官方资料在设定里没打开时也不列
		if b.Name == tools.NameLookupVendorDocs && (s.VendorDocsOn == nil || !s.VendorDocsOn()) {
			continue
		}
		out.Builtins = append(out.Builtins, BuiltinView{BuiltinInfo: b, Enabled: b.Locked || !set.BuiltinDisabled(b.Name)})
	}
	for _, server := range env.MCPServers {
		view := ServerView{
			ID: server.ID, Name: server.Name, Description: server.Description,
			Transport: server.Transport, Access: accessText(server.Access),
			Enabled: !set.ServerDisabled(server.ID), Tools: []ToolView{},
		}
		descriptions := map[string]string{}
		if probe && lister != nil {
			view.Probe, descriptions = probeServer(ctx, lister, scope, server)
		}
		for _, name := range server.AllowedTools {
			view.Tools = append(view.Tools, ToolView{
				Name: name, Description: descriptions[name],
				Enabled: !set.items[setKey(KindMCPTool, MCPToolTarget(server.ID, name))],
			})
		}
		out.MCPServers = append(out.MCPServers, view)
	}
	return out, nil
}

// probeServer 连接一个 MCP 服务，返回连接结果和各工具的说明。
func probeServer(ctx context.Context, lister ToolLister, scope inventory.Scope, server inventory.MCPServer) (*ProbeResult, map[string]string) {
	descriptions := map[string]string{}
	list, missing, err := lister.Tools(ctx, scope.ResourceRef(server.ID), server)
	if err != nil {
		return &ProbeResult{Error: fmt.Sprintf("连不上：%v", err)}, descriptions
	}
	for _, t := range list {
		descriptions[t.Name] = t.Description
	}
	return &ProbeResult{OK: true, Missing: missing}, descriptions
}

// accessText 把权限级别翻译成页面上的文字。
func accessText(access string) string {
	if access == "" || access == "read_only" {
		return "只读"
	}
	return access
}
