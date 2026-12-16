package inventory

import (
	"fmt"
	"strings"
	"time"
)

// 本文件提供“按标识查找资源”的方法。所有查找都必须先给出 Scope（项目 + 环境），
// 这样一个环境的对话不可能拿到另一个环境的资源。

// Scopes 列出所有“项目 + 环境”，供页面让用户选择。
func (inv *Inventory) Scopes() []ScopeSummary {
	var result []ScopeSummary
	for _, project := range inv.current().Projects {
		for _, env := range project.Environments {
			result = append(result, ScopeSummary{
				Scope:           Scope{ProjectID: project.ID, Environment: env.ID},
				ProjectName:     project.Name,
				EnvironmentName: env.Name,
				ProjectDesc:     project.Description,
				Description:     env.Description,
				Timezone:        env.Timezone,
				Color:           env.Color,
				AnswerLanguage:  env.AnswerLanguage,
				Isolated:        env.Isolated,
			})
		}
	}
	return result
}

// ScopeSummary 是给页面看的“项目 + 环境”简介。
type ScopeSummary struct {
	Scope
	ProjectName     string `json:"project_name"`
	EnvironmentName string `json:"environment_name"`
	ProjectDesc     string `json:"project_description,omitempty"`
	Description     string `json:"description,omitempty"` // 环境的说明
	Timezone        string `json:"timezone"`
	Color           string `json:"color,omitempty"`           // 色点颜色，空表示没选（灰色）
	AnswerLanguage  string `json:"answer_language,omitempty"` // 无人提问时的答复语言，空表示中文
	Isolated        bool   `json:"isolated,omitempty"`        // 不允许从别的环境来查
}

// Environment 找到一个环境。找不到时返回错误。
func (inv *Inventory) Environment(scope Scope) (*Environment, error) {
	file := inv.current()
	for pi := range file.Projects {
		project := &file.Projects[pi]
		if project.ID != scope.ProjectID {
			continue
		}
		for ei := range project.Environments {
			if project.Environments[ei].ID == scope.Environment {
				return &project.Environments[ei], nil
			}
		}
	}
	return nil, fmt.Errorf("资源登记里没有 %s", scope)
}

// Location 返回环境的时区。校验时已确认时区有效，这里出错只可能是编程错误。
func (inv *Inventory) Location(scope Scope) (*time.Location, error) {
	env, err := inv.Environment(scope)
	if err != nil {
		return nil, err
	}
	return time.LoadLocation(env.Timezone)
}

// Host 在环境里按 ID 找主机。
func (inv *Inventory) Host(scope Scope, hostID string) (*Host, error) {
	env, err := inv.Environment(scope)
	if err != nil {
		return nil, err
	}
	for i := range env.Hosts {
		if env.Hosts[i].ID == hostID {
			return &env.Hosts[i], nil
		}
	}
	return nil, fmt.Errorf("%s 里没有登记主机 %q", scope, hostID)
}

// Middleware 在环境里按 ID 找中间件。
func (inv *Inventory) Middleware(scope Scope, id string) (*Middleware, error) {
	env, err := inv.Environment(scope)
	if err != nil {
		return nil, err
	}
	for i := range env.Middlewares {
		if env.Middlewares[i].ID == id {
			return &env.Middlewares[i], nil
		}
	}
	return nil, fmt.Errorf("%s 里没有登记中间件 %q", scope, id)
}

// Prometheus 找到要查询的 Prometheus：
//   - 传了 ID：按 ID 找，并确认类型是 prometheus；
//   - 没传 ID：环境里只有一个 Prometheus 时直接用它，有多个时要求指明。
func (inv *Inventory) Prometheus(scope Scope, id string) (*Middleware, error) {
	return inv.dataSource(scope, id, MiddlewarePrometheus, "Prometheus")
}

// LogSource 找到要查询的日志来源（Loki 等，见 LogSourceTypes），规则和 Prometheus 一样：
// 传了 ID 按 ID 找并确认是日志来源；没传 ID 时环境里只有一个日志来源就用它，有多个时要求指明。
func (inv *Inventory) LogSource(scope Scope, id string) (*Middleware, error) {
	if id != "" {
		mw, err := inv.Middleware(scope, id)
		if err != nil {
			return nil, err
		}
		if !mw.IsLogSource() {
			return nil, fmt.Errorf("%s 不是能直接查询的日志来源（类型为 %s，目前支持 %s）",
				scope.ResourceRef(id), mw.Type, strings.Join(LogSourceTypes, "、"))
		}
		return mw, nil
	}
	found := inv.LogSources(scope)
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("%s 没有登记能直接查询的日志来源（目前支持 %s）", scope, strings.Join(LogSourceTypes, "、"))
	case 1:
		return &found[0], nil
	default:
		ids := make([]string, 0, len(found))
		for _, mw := range found {
			ids = append(ids, mw.ID)
		}
		return nil, fmt.Errorf("%s 登记了 %d 个日志来源（%s），请指明 source_id", scope, len(found), strings.Join(ids, "、"))
	}
}

// LogSources 返回环境里登记的全部日志来源（环境不存在时返回空）。
func (inv *Inventory) LogSources(scope Scope) []Middleware {
	env, err := inv.Environment(scope)
	if err != nil {
		return nil
	}
	var found []Middleware
	for _, mw := range env.Middlewares {
		if mw.IsLogSource() {
			found = append(found, mw)
		}
	}
	return found
}

// dataSource 按 ID 或类型找一个内置查询的数据源；name 是报错里给人看的名字。
func (inv *Inventory) dataSource(scope Scope, id, kind, name string) (*Middleware, error) {
	if id != "" {
		mw, err := inv.Middleware(scope, id)
		if err != nil {
			return nil, err
		}
		if mw.Type != kind {
			return nil, fmt.Errorf("%s 不是 %s（类型为 %s）", scope.ResourceRef(id), name, mw.Type)
		}
		return mw, nil
	}

	env, err := inv.Environment(scope)
	if err != nil {
		return nil, err
	}
	var found []*Middleware
	for i := range env.Middlewares {
		if env.Middlewares[i].Type == kind {
			found = append(found, &env.Middlewares[i])
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("%s 没有登记 %s", scope, name)
	case 1:
		return found[0], nil
	default:
		return nil, fmt.Errorf("%s 登记了 %d 个 %s，请指明 datasource_id", scope, len(found), name)
	}
}

// GrafanaFor 返回可以打开这个 Prometheus（或 Loki）查询的 Grafana 和数据源 UID。
// 没有配置关联时返回 nil，调用方就不生成链接，而不是报错。
func (inv *Inventory) GrafanaFor(scope Scope, source *Middleware) (*Middleware, string) {
	if source.GrafanaLink == nil {
		return nil, ""
	}
	grafana, err := inv.Middleware(scope, source.GrafanaLink.GrafanaID)
	if err != nil {
		return nil, ""
	}
	return grafana, source.GrafanaLink.DatasourceUID
}

// MCPServers 返回环境里登记的 MCP 接入。
func (inv *Inventory) MCPServers(scope Scope) ([]MCPServer, error) {
	env, err := inv.Environment(scope)
	if err != nil {
		return nil, err
	}
	return env.MCPServers, nil
}

// AlertSource 找到一个告警来源。找不到时返回错误。
func (inv *Inventory) AlertSource(scope Scope, id string) (*AlertSource, error) {
	env, err := inv.Environment(scope)
	if err != nil {
		return nil, err
	}
	for i := range env.AlertSources {
		if env.AlertSources[i].ID == id {
			return &env.AlertSources[i], nil
		}
	}
	return nil, fmt.Errorf("%s 没有登记告警来源 %q", scope, id)
}

// Timeout 返回单次工具调用的超时，没填时默认 30 秒。
func (server MCPServer) Timeout() time.Duration {
	if server.TimeoutSeconds == 0 {
		return 30 * time.Second
	}
	return time.Duration(server.TimeoutSeconds) * time.Second
}

// SSHPort 返回 SSH 端口，没填时默认 22。
func (login SSHLogin) SSHPort() int {
	if login.Port == 0 {
		return 22
	}
	return login.Port
}

// GrafanaOrgID 返回 Grafana 组织 ID，没填时默认 1。
func (mw Middleware) GrafanaOrgID() int {
	if mw.OrgID == 0 {
		return 1
	}
	return mw.OrgID
}

// LinkBaseURL 返回生成浏览器链接时使用的地址：优先 BrowserURL，没填就用 URL。
func (mw Middleware) LinkBaseURL() string {
	if mw.BrowserURL != "" {
		return mw.BrowserURL
	}
	return mw.URL
}

// Project 按 ID 找项目。
func (inv *Inventory) Project(projectID string) (*Project, error) {
	file := inv.current()
	for i := range file.Projects {
		if file.Projects[i].ID == projectID {
			return &file.Projects[i], nil
		}
	}
	return nil, fmt.Errorf("资源登记里没有项目 %q", projectID)
}

// Projects 列出所有项目（知识库平台用：没有环境的项目也有通用库）。返回的是副本。
func (inv *Inventory) Projects() []Project {
	file := inv.current()
	out := make([]Project, len(file.Projects))
	copy(out, file.Projects)
	return out
}
