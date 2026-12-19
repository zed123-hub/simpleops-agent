package inventory

import (
	"maps"
	"slices"
	"sort"
)

// stdio 方式的 MCP 服务是 SimpleOps 在本机启动的一个程序（命令 + 参数 + 环境变量）。
// 登记它等于让 SimpleOps 以自己的身份运行这个程序，所以每次新增、修改、删除都要单独记一条操作日志，
// 写清楚命令和参数，事后能查到“谁在什么时候让 SimpleOps 跑了什么”。
// （stdio MCP 本身不加限制：用户定的，封了这个还会有别的能执行命令的 MCP。）

// 一次保存里 stdio MCP 服务的变化。
const (
	StdioCreate = "create"
	StdioUpdate = "update"
	StdioDelete = "delete"
)

// StdioMCPChange 是一次保存里一个 stdio MCP 服务的变化。
type StdioMCPChange struct {
	Op          string // StdioCreate / StdioUpdate / StdioDelete
	ProjectID   string
	Environment string
	// Server 是改后的那份；删除时是删掉的那份。
	Server MCPServer
}

// stdioKey 定位一个 MCP 服务：同一个 ID 在不同环境里是不同的服务。
type stdioKey struct{ project, env, id string }

// diffStdioMCP 比较保存前后的登记，找出 stdio MCP 服务的新增、修改和删除。
// 只看会影响“跑什么程序”的字段（命令、参数、环境变量），改名字、改说明、改允许的工具不算。
// 从 http 改成 stdio 算新增，从 stdio 改成 http 算删除；搬到别的环境算一删一增。
func diffStdioMCP(before, after File) []StdioMCPChange {
	old, next := stdioServers(before), stdioServers(after)
	var changes []StdioMCPChange
	for key, s := range next {
		prev, ok := old[key]
		switch {
		case !ok:
			changes = append(changes, StdioMCPChange{Op: StdioCreate, ProjectID: key.project, Environment: key.env, Server: s})
		case !sameLaunch(prev, s):
			changes = append(changes, StdioMCPChange{Op: StdioUpdate, ProjectID: key.project, Environment: key.env, Server: s})
		}
	}
	for key, s := range old {
		if _, ok := next[key]; !ok {
			changes = append(changes, StdioMCPChange{Op: StdioDelete, ProjectID: key.project, Environment: key.env, Server: s})
		}
	}
	// 顺序固定，操作日志和测试都好看。
	sort.Slice(changes, func(i, j int) bool {
		a, b := changes[i], changes[j]
		if a.ProjectID != b.ProjectID {
			return a.ProjectID < b.ProjectID
		}
		if a.Environment != b.Environment {
			return a.Environment < b.Environment
		}
		return a.Server.ID < b.Server.ID
	})
	return changes
}

// stdioServers 列出登记里所有 stdio 方式的 MCP 服务。
func stdioServers(file File) map[stdioKey]MCPServer {
	out := map[stdioKey]MCPServer{}
	for _, p := range file.Projects {
		for _, env := range p.Environments {
			for _, s := range env.MCPServers {
				if s.Transport == MCPTransportStdio {
					out[stdioKey{p.ID, env.ID, s.ID}] = s
				}
			}
		}
	}
	return out
}

// sameLaunch 判断两份登记启动的是不是同一个程序（命令、参数、环境变量都一样）。
func sameLaunch(a, b MCPServer) bool {
	return a.Command == b.Command && slices.Equal(a.Args, b.Args) &&
		maps.Equal(a.Env, b.Env) && maps.Equal(a.SecretEnv, b.SecretEnv)
}
