package httpapi

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// getInfo 返回系统信息（默认模型等），页面顶部显示。GET /api/v1/info
func (h *Handlers) getInfo(c *gin.Context) {
	writable := h.Editor.Writable() == nil
	c.JSON(http.StatusOK, gin.H{"model": h.Models.DefaultName(), "inventory_writable": writable})
}

// listScopes 列出所有“项目 + 环境”，供页面选择。GET /api/v1/scopes
func (h *Handlers) listScopes(c *gin.Context) {
	scopes := h.Inventory.Scopes()
	if p := principalOf(c); len(p.Projects) > 0 { // 知识库平台限定了项目的接口令牌只看到那几个项目
		visible := scopes[:0:0]
		for _, s := range scopes {
			if p.AllowsProject(s.ProjectID) {
				visible = append(visible, s)
			}
		}
		scopes = visible
	}
	c.JSON(http.StatusOK, gin.H{"scopes": scopes})
}

// hostResponse 是返回给页面的主机信息。给人看可以显示地址和账号名，但不返回凭据引用。
type hostResponse struct {
	ID               string            `json:"id"`
	Ref              string            `json:"ref"`
	Name             string            `json:"name"`
	Address          string            `json:"address"`
	SSHPort          int               `json:"ssh_port"`
	SSHUser          string            `json:"ssh_user"`
	Roles            []string          `json:"roles"`
	Description      string            `json:"description"`
	PrometheusLabels map[string]string `json:"prometheus_labels"`
	LogLabels        map[string]string `json:"log_labels"`
}

// middlewareResponse 是返回给页面的中间件信息。
type middlewareResponse struct {
	ID          string `json:"id"`
	Ref         string `json:"ref"`
	Type        string `json:"type"`
	Name        string `json:"name"`
	URL         string `json:"url"` // 给人点开的地址
	Description string `json:"description"`
	Username    string `json:"username,omitempty"`
	// Access 说明 Agent 怎么访问它：内置查询、经某个 MCP 接入，或只登记。
	Access string `json:"access"`
}

// mcpServerResponse 是返回给页面的 MCP 接入信息。不返回程序路径、地址、环境变量和凭据。
type mcpServerResponse struct {
	ID           string   `json:"id"`
	Ref          string   `json:"ref"`
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Transport    string   `json:"transport"`
	MiddlewareID string   `json:"middleware_id,omitempty"`
	AllowedTools []string `json:"allowed_tools"`
	// SearchTool 不为空表示登记成了知识库（Agent 把它当知识库查），值是检索工具名
	SearchTool string `json:"knowledge_search_tool,omitempty"`
}

// listResources 返回某个环境登记的资源（不含任何凭据）。GET /api/v1/resources?project_id=&environment=
func (h *Handlers) listResources(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok {
		return
	}
	env, err := h.Inventory.Environment(scope)
	if err != nil {
		errorJSON(c, http.StatusNotFound, err.Error())
		return
	}

	hosts := make([]hostResponse, 0, len(env.Hosts))
	for _, host := range env.Hosts {
		hosts = append(hosts, hostResponse{
			ID: host.ID, Ref: scope.ResourceRef(host.ID), Name: host.Name, Address: host.Address,
			SSHPort: host.SSH.SSHPort(), SSHUser: host.SSH.User, Roles: host.Roles,
			Description: host.Description, PrometheusLabels: host.PrometheusLabels, LogLabels: host.LogLabels,
		})
	}
	middlewares := make([]middlewareResponse, 0, len(env.Middlewares))
	for _, mw := range env.Middlewares {
		middlewares = append(middlewares, middlewareResponse{
			ID: mw.ID, Ref: scope.ResourceRef(mw.ID), Type: mw.Type, Name: mw.Name, URL: mw.LinkBaseURL(),
			Description: mw.Description, Username: mw.Auth.Username, Access: accessDescription(mw, env.MCPServers),
		})
	}
	mcpServers := make([]mcpServerResponse, 0, len(env.MCPServers))
	for _, server := range env.MCPServers {
		item := mcpServerResponse{
			ID: server.ID, Ref: scope.ResourceRef(server.ID), Name: server.Name, Description: server.Description,
			Transport: server.Transport, MiddlewareID: server.MiddlewareID, AllowedTools: server.AllowedTools,
		}
		if server.Knowledge != nil {
			item.SearchTool = server.Knowledge.SearchTool
		}
		mcpServers = append(mcpServers, item)
	}
	c.JSON(http.StatusOK, gin.H{
		"timezone": env.Timezone, "hosts": hosts, "middlewares": middlewares, "mcp_servers": mcpServers,
		"alert_sources": alertSourceViews(scope, env.AlertSources),
	})
}

// accessDescription 用一句话说明 Agent 怎么访问这个中间件。
func accessDescription(mw inventory.Middleware, servers []inventory.MCPServer) string {
	var ways []string
	if mw.BuiltinQuery() {
		ways = append(ways, "内置只读查询")
	}
	for _, server := range servers {
		if server.MiddlewareID == mw.ID {
			ways = append(ways, "MCP："+server.Name)
		}
	}
	switch {
	case len(ways) > 0:
		return strings.Join(ways, "；")
	case mw.Type == inventory.MiddlewareGrafana:
		return "只用于生成证据链接"
	default:
		return "只登记，Agent 不能直接查询"
	}
}
