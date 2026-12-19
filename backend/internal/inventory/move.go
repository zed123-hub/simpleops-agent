package inventory

import (
	"fmt"
	"slices"
)

// 搬服务器：新装时 Agent 所在的机器先登记在“默认项目 / 默认环境”里，
// 以后要把它（连同相关的中间件、MCP 服务、告警来源）整体搬到真正的项目和环境。
//
// 中间件没有“在哪台服务器上”这一项，所以搬哪些由页面列出来让人勾（默认勾地址指向这台机器的），
// 这里只负责：检查勾选的东西都在、目标环境没有同名的、搬完以后关联关系不断，然后一次性保存——要么全搬，要么都不动。
// 故障、对话、知识库这些历史记录不跟着走，留在原环境。

// Move 描述一次搬迁。
type Move struct {
	FromProject string `json:"from_project"`
	FromEnv     string `json:"from_env"`
	ToProject   string `json:"to_project"`
	ToEnv       string `json:"to_env"`
	// HostID 是要搬的服务器（必填）。
	HostID string `json:"host_id"`
	// 跟着一起搬的中间件、MCP 服务、告警来源（可以都不选）。
	Middlewares  []string `json:"middlewares"`
	MCPServers   []string `json:"mcp_servers"`
	AlertSources []string `json:"alert_sources"`
}

// MoveResult 是搬完的结果：搬了什么，以及告警来源的新推送地址（要去监控系统里改）。
type MoveResult struct {
	Moved          []string          `json:"moved"`            // “主机 simpleops-01”这样的列表，写操作日志用
	AlertSourceURL map[string]string `json:"alert_source_url"` // 告警来源 ID → 新的推送路径
	StdioMCP       []StdioMCPChange  `json:"-"`                // 搬走的 stdio MCP 服务（一删一增），写操作日志用
}

// Move 把一台服务器和勾选的资源从一个环境搬到另一个环境（可以是别的项目）。
func (e *Editor) Move(m Move) (MoveResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	file, err := cloneFile(*e.inv.current())
	if err != nil {
		return MoveResult{}, err
	}
	result, problems := applyMove(&file, m)
	if len(problems) > 0 {
		return MoveResult{}, &ValidationError{Problems: problems}
	}
	stdio, err := e.save(file)
	if err != nil {
		return MoveResult{}, err
	}
	result.StdioMCP = stdio
	return result, nil
}

// applyMove 在副本上执行搬迁，返回结果或全部问题（有问题时副本直接丢弃）。
func applyMove(file *File, m Move) (MoveResult, []string) {
	result := MoveResult{AlertSourceURL: map[string]string{}}
	if m.HostID == "" {
		return result, []string{"请选择要搬的服务器"}
	}
	if m.FromProject == m.ToProject && m.FromEnv == m.ToEnv {
		return result, []string{"目标环境和现在的环境是同一个"}
	}
	from, err := findEnvironment(file, m.FromProject, m.FromEnv)
	if err != nil {
		return result, []string{err.Error()}
	}
	to, err := findEnvironment(file, m.ToProject, m.ToEnv)
	if err != nil {
		return result, []string{err.Error()}
	}

	var problems []string
	report := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	// 1. 勾选的东西都要在原环境里。
	hosts := []string{m.HostID}
	check := func(kind string, ids []string, exists func(string) bool) {
		for _, id := range ids {
			if !exists(id) {
				report("原环境里没有%s %q", kindName(kind), id)
			}
		}
	}
	check(KindHost, hosts, func(id string) bool { return slices.ContainsFunc(from.Hosts, func(h Host) bool { return h.ID == id }) })
	check(KindMiddleware, m.Middlewares, func(id string) bool {
		return slices.ContainsFunc(from.Middlewares, func(x Middleware) bool { return x.ID == id })
	})
	check(KindMCPServer, m.MCPServers, func(id string) bool {
		return slices.ContainsFunc(from.MCPServers, func(x MCPServer) bool { return x.ID == id })
	})
	check(KindAlertSource, m.AlertSources, func(id string) bool {
		return slices.ContainsFunc(from.AlertSources, func(x AlertSource) bool { return x.ID == id })
	})

	// 2. 目标环境里不能有同名的（同一环境里主机、中间件、MCP 服务、告警来源共用一个 ID 空间）。
	taken := map[string]bool{}
	for _, h := range to.Hosts {
		taken[h.ID] = true
	}
	for _, x := range to.Middlewares {
		taken[x.ID] = true
	}
	for _, x := range to.MCPServers {
		taken[x.ID] = true
	}
	for _, x := range to.AlertSources {
		taken[x.ID] = true
	}
	for _, id := range slices.Concat(hosts, m.Middlewares, m.MCPServers, m.AlertSources) {
		if taken[id] {
			report("目标环境 %s/%s 里已经有叫 %q 的资源，请先在原环境里改个 ID 再搬", m.ToProject, m.ToEnv, id)
		}
	}

	// 3. 关联关系不能断：MCP 服务、告警来源、Prometheus/Loki 的 grafana_link 指向的中间件要和它们在同一个环境。
	moving := map[string]bool{}
	for _, id := range m.Middlewares {
		moving[id] = true
	}
	movingMCP := map[string]bool{}
	for _, id := range m.MCPServers {
		movingMCP[id] = true
	}
	movingAlert := map[string]bool{}
	for _, id := range m.AlertSources {
		movingAlert[id] = true
	}
	linkBroken := func(what, id string, itemMoves bool, middlewareID string) {
		if middlewareID == "" || itemMoves == moving[middlewareID] {
			return
		}
		if itemMoves {
			report("%s %q 关联着中间件 %q，要一起搬（或者先去掉关联）", what, id, middlewareID)
		} else {
			report("中间件 %q 要搬走，但留下的%s %q 还关联着它：一起搬，或者先去掉关联", middlewareID, what, id)
		}
	}
	for _, x := range from.MCPServers {
		linkBroken("MCP 服务", x.ID, movingMCP[x.ID], x.MiddlewareID)
	}
	for _, x := range from.AlertSources {
		linkBroken("告警来源", x.ID, movingAlert[x.ID], x.MiddlewareID)
	}
	for _, x := range from.Middlewares {
		if x.GrafanaLink != nil {
			linkBroken("中间件", x.ID, moving[x.ID], x.GrafanaLink.GrafanaID)
		}
	}
	if len(problems) > 0 {
		return result, problems
	}

	// 4. 搬：从原环境拿出来，按原来的顺序接到目标环境后面。
	from.Hosts, to.Hosts = moveItems(from.Hosts, to.Hosts, map[string]bool{m.HostID: true}, func(x Host) string { return x.ID })
	result.Moved = append(result.Moved, "主机 "+m.HostID)
	from.Middlewares, to.Middlewares = moveItems(from.Middlewares, to.Middlewares, moving, func(x Middleware) string { return x.ID })
	from.MCPServers, to.MCPServers = moveItems(from.MCPServers, to.MCPServers, movingMCP, func(x MCPServer) string { return x.ID })
	from.AlertSources, to.AlertSources = moveItems(from.AlertSources, to.AlertSources, movingAlert, func(x AlertSource) string { return x.ID })
	for _, id := range m.Middlewares {
		result.Moved = append(result.Moved, "中间件 "+id)
	}
	for _, id := range m.MCPServers {
		result.Moved = append(result.Moved, "MCP 服务 "+id)
	}
	for _, id := range m.AlertSources {
		result.Moved = append(result.Moved, "告警来源 "+id)
		result.AlertSourceURL[id] = fmt.Sprintf("/api/v1/alerts/%s/%s/%s", m.ToProject, m.ToEnv, id)
	}
	if from.Hosts == nil {
		from.Hosts = []Host{} // 保持 "hosts": [] 的写法，和新装时的登记一致
	}
	if from.Middlewares == nil {
		from.Middlewares = []Middleware{}
	}
	return result, nil
}

// moveItems 把 list 里 ID 在 ids 中的项按原顺序挪到 target 后面。
func moveItems[T any](list, target []T, ids map[string]bool, idOf func(T) string) (kept, moved []T) {
	moved = target
	for _, x := range list {
		if ids[idOf(x)] {
			moved = append(moved, x)
		} else {
			kept = append(kept, x)
		}
	}
	return kept, moved
}
