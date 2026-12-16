package tools

import (
	"context"
	"fmt"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// listResourcesInput 是 list_resources 的参数。
type listResourcesInput struct {
	Environment string `json:"environment,omitempty" jsonschema_description:"可选。要看同一项目里别的环境的登记时填那个环境的 ID，不填就是当前环境"`
}

// hostView 是给模型看的主机信息。
// 注意：不包含 SSH 地址、账号和凭据。模型只需要知道“有哪台机器、叫什么”，
// 真正连接时由工具根据主机 ID 在服务端查找地址和凭据。
type hostView struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	Roles            []string          `json:"roles,omitempty"`
	Description      string            `json:"description,omitempty"`
	PrometheusLabels map[string]string `json:"prometheus_labels,omitempty"`
	LogLabels        map[string]string `json:"log_labels,omitempty"`
}

// middlewareView 是给模型看的中间件信息，同样不含网址和账号。
type middlewareView struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// mcpServerView 是给模型看的 MCP 接入信息，不含程序路径、地址和凭据。
type mcpServerView struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	MiddlewareID string `json:"middleware_id,omitempty"`
}

// newListResourcesTool 创建“查看资源登记”工具。
func newListResourcesTool(rc *runContext) (tool.BaseTool, error) {
	return utils.InferTool(NameListResources,
		"列出当前项目环境里登记的全部主机、中间件和 MCP 接入（ID、名称、角色、Prometheus 标签和日志标签）。"+
			"不确定有哪些机器、或需要主机 ID 时先调用它。查别的环境的主机前，先用 environment 参数看那个环境的登记。",
		func(ctx context.Context, in listResourcesInput) (Output, error) {
			there, denied := rc.enter(ctx, in.Environment, NameListResources, evidence.Evidence{
				Kind: evidence.KindInventory, Title: "资源登记", Query: NameListResources})
			if denied != nil {
				return *denied, nil
			}
			return there.done(ctx, NameListResources, there.listResources(), NameListResources), nil
		})
}

// listResources 列出 rc 所在环境的登记，留一条证据。
func (rc *runContext) listResources() Output {
	env, err := rc.deps.Inventory.Environment(rc.scope)
	if err != nil {
		return rc.record(evidence.Evidence{
			Kind: evidence.KindInventory, Title: "资源登记", Target: rc.scope.String(),
			Query: NameListResources, Status: evidence.StatusError, Error: err.Error(),
			Summary: "读取资源登记失败",
		}, nil)
	}

	hosts := make([]hostView, 0, len(env.Hosts))
	for _, h := range env.Hosts {
		hosts = append(hosts, hostView{ID: h.ID, Name: h.Name, Roles: h.Roles,
			Description: h.Description, PrometheusLabels: h.PrometheusLabels, LogLabels: h.LogLabels})
	}
	middlewares := make([]middlewareView, 0, len(env.Middlewares))
	for _, m := range env.Middlewares {
		middlewares = append(middlewares, middlewareView{ID: m.ID, Type: m.Type,
			Name: m.Name, Description: m.Description})
	}

	mcpServers := make([]mcpServerView, 0, len(env.MCPServers))
	for _, s := range env.MCPServers {
		mcpServers = append(mcpServers, mcpServerView{ID: s.ID, Name: s.Name,
			Description: s.Description, MiddlewareID: s.MiddlewareID})
	}

	return rc.record(evidence.Evidence{
		Kind:   evidence.KindInventory,
		Title:  "资源登记：" + env.Name,
		Target: rc.scope.String(),
		Query:  NameListResources,
		Status: evidence.StatusOK,
		Summary: fmt.Sprintf("登记了 %d 台主机、%d 个中间件、%d 个 MCP 接入",
			len(hosts), len(middlewares), len(mcpServers)),
	}, rc.foreignNote(map[string]any{"hosts": hosts, "middlewares": middlewares, "mcp_servers": mcpServers},
		"这是环境“%s”的登记。主机、Prometheus、日志带上 environment 参数可以查；MCP 接入只能在那个环境的会话里用。"))
}
