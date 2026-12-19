package inventory

import (
	"fmt"
	"strings"
	"testing"
)

// 保存前后 stdio MCP 服务的变化：新增、改命令、删除、换成 http，以及只改名字不算变化。
func TestDiffStdioMCP(t *testing.T) {
	file := func(servers ...MCPServer) File {
		return File{Version: 1, Projects: []Project{{ID: "demo", Environments: []Environment{{ID: "dev", MCPServers: servers}}}}}
	}
	stdio := func(id, command string, args ...string) MCPServer {
		return MCPServer{ID: id, Name: id, Transport: MCPTransportStdio, Command: command, Args: args}
	}
	grafana := stdio("grafana", "/opt/mcp/grafana", "--read-only")
	renamed := grafana
	renamed.Name, renamed.AllowedTools = "Grafana（改名）", []string{"search_dashboards"}
	newArgs := stdio("grafana", "/opt/mcp/grafana", "--read-only", "--debug")
	withEnv := grafana
	withEnv.Env = map[string]string{"GRAFANA_URL": "http://grafana:3000"}
	toHTTP := MCPServer{ID: "grafana", Transport: MCPTransportHTTP, URL: "http://127.0.0.1:8000/mcp"}

	cases := []struct {
		name          string
		before, after File
		want          string
	}{
		{"新增", file(), file(grafana), "create demo/dev/grafana"},
		{"只改名字和工具不算", file(grafana), file(renamed), ""},
		{"改参数", file(grafana), file(newArgs), "update demo/dev/grafana"},
		{"改环境变量", file(grafana), file(withEnv), "update demo/dev/grafana"},
		{"删除", file(grafana, stdio("toolbox", "/opt/mcp/toolbox")), file(grafana), "delete demo/dev/toolbox"},
		{"换成 http 算删除", file(grafana), file(toHTTP), "delete demo/dev/grafana"},
		{"http 不管", file(toHTTP), file(), ""},
	}
	for _, c := range cases {
		var got []string
		for _, ch := range diffStdioMCP(c.before, c.after) {
			got = append(got, fmt.Sprintf("%s %s/%s/%s", ch.Op, ch.ProjectID, ch.Environment, ch.Server.ID))
		}
		if strings.Join(got, "; ") != c.want {
			t.Errorf("%s：得到 %q，应为 %q", c.name, strings.Join(got, "; "), c.want)
		}
	}
}
