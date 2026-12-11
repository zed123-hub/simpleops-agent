package inventory

import (
	"os"
	"strings"
	"testing"
)

// validJSON 是一份最小但完整的合法登记，测试用例在它基础上改动。
const validJSON = `{
  "version": 1,
  "projects": [{
    "id": "demo", "name": "演示项目",
    "environments": [{
      "id": "dev", "name": "开发", "timezone": "Asia/Tokyo",
      "hosts": [{
        "id": "vm-01", "name": "虚拟机", "address": "192.0.2.10",
        "ssh": {"user": "simpleops_ro", "auth_method": "private_key",
                "credential_ref": "file:/etc/simpleops/keys/simpleops_ro",
                "host_key_fingerprint": "SHA256:abc"}
      }],
      "middlewares": [
        {"id": "prometheus", "type": "prometheus", "name": "Prometheus",
         "url": "http://192.0.2.10:9090", "auth": {"method": "none"},
         "grafana_link": {"grafana_id": "grafana", "datasource_uid": "prom"}},
        {"id": "grafana", "type": "grafana", "name": "Grafana",
         "url": "http://192.0.2.10:3000",
         "auth": {"method": "basic", "username": "viewer", "credential_ref": "env:GRAFANA_PW"}}
      ]
    }]
  }]
}`

func TestParseValidInventory(t *testing.T) {
	inv, err := Parse([]byte(validJSON))
	if err != nil {
		t.Fatalf("合法登记不应报错: %v", err)
	}

	scope := Scope{ProjectID: "demo", Environment: "dev"}
	host, err := inv.Host(scope, "vm-01")
	if err != nil || host.SSH.SSHPort() != 22 {
		t.Fatalf("应能找到主机且默认端口为 22，得到 host=%v err=%v", host, err)
	}

	prom, err := inv.Prometheus(scope, "")
	if err != nil {
		t.Fatalf("只有一个 Prometheus 时不传 ID 也应找到: %v", err)
	}
	grafana, uid := inv.GrafanaFor(scope, prom)
	if grafana == nil || uid != "prom" {
		t.Fatalf("应能找到关联的 Grafana，得到 %v %q", grafana, uid)
	}
}

func TestScopeIsolation(t *testing.T) {
	inv, _ := Parse([]byte(validJSON))
	// 另一个环境不能拿到 dev 的主机。
	if _, err := inv.Host(Scope{ProjectID: "demo", Environment: "prod"}, "vm-01"); err == nil {
		t.Fatal("跨环境查找主机应该失败")
	}
}

func TestRejectPlaintextPassword(t *testing.T) {
	// 把凭据引用换成明文，应该被拒绝。
	bad := strings.Replace(validJSON, `"env:GRAFANA_PW"`, `"MyPassword123"`, 1)
	_, err := Parse([]byte(bad))
	if err == nil || !strings.Contains(err.Error(), "env: 或 file:") {
		t.Fatalf("明文密码应被拒绝，得到: %v", err)
	}
	// 错误信息里不能出现明文本身。
	if strings.Contains(err.Error(), "MyPassword123") {
		t.Fatal("错误信息不应回显明文密码")
	}
}

func TestRejectUnknownField(t *testing.T) {
	bad := strings.Replace(validJSON, `"user": "simpleops_ro"`, `"user": "simpleops_ro", "password": "x"`, 1)
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatal("出现未知字段（如 password）时应报错")
	}
}

func TestRejectDuplicateIDAcrossHostAndMiddleware(t *testing.T) {
	bad := strings.Replace(validJSON, `"id": "grafana", "type"`, `"id": "vm-01", "type"`, 1)
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatal("同一环境里主机和中间件同名应报错")
	}
}

func TestExampleInventoriesAreValid(t *testing.T) {
	// 仓库里附带的示例登记文件（含演示环境用的那份）必须始终能通过校验。
	// inventory.default.json 是安装包里新装用的那份（只有默认项目、默认环境），install.sh 会把 UTC 换成本机时区。
	for _, name := range []string{"configs/inventory.default.json", "configs/inventory.example.json", "configs/inventory.full-example.json",
		"examples/demo-env/inventory.demo.json"} {
		raw, err := os.ReadFile("../../../" + name)
		if err != nil {
			t.Fatalf("读取示例文件 %s 失败: %v", name, err)
		}
		if _, err := Parse(raw); err != nil {
			t.Fatalf("示例登记文件 %s 校验失败: %v", name, err)
		}
	}
}

// withMCPServer 在 validJSON 的 dev 环境里加入一个 MCP 接入（server 是它的 JSON）。
func withMCPServer(server string) []byte {
	return []byte(strings.Replace(validJSON, `"middlewares": [`, `"mcp_servers": [`+server+`],
      "middlewares": [`, 1))
}

func TestMCPServerValid(t *testing.T) {
	inv, err := Parse(withMCPServer(`{"id": "grafana-mcp", "name": "Grafana MCP", "middleware_id": "grafana",
	  "transport": "stdio", "command": "/usr/local/bin/mcp-grafana", "args": ["--disable-write"],
	  "env": {"GRAFANA_URL": "http://127.0.0.1:3000"},
	  "secret_env": {"GRAFANA_SERVICE_ACCOUNT_TOKEN": "env:GRAFANA_TOKEN"},
	  "allowed_tools": ["search_dashboards"]}`))
	if err != nil {
		t.Fatalf("合法的 MCP 接入不应报错: %v", err)
	}
	servers, _ := inv.MCPServers(Scope{ProjectID: "demo", Environment: "dev"})
	if len(servers) != 1 || servers[0].Timeout().Seconds() != 30 {
		t.Fatalf("应能找到 MCP 接入且默认超时 30 秒，得到 %+v", servers)
	}
}

func TestMCPServerRejectsUnsafeConfig(t *testing.T) {
	cases := map[string]struct{ server, want string }{
		"没有列出允许的工具": {
			`{"id": "m", "name": "M", "transport": "stdio", "command": "/bin/m", "allowed_tools": []}`,
			"allowed_tools 不能为空"},
		"用通配符放开全部工具": {
			`{"id": "m", "name": "M", "transport": "stdio", "command": "/bin/m", "allowed_tools": ["*"]}`,
			"不支持通配符"},
		"secret_env 写了明文": {
			`{"id": "m", "name": "M", "transport": "stdio", "command": "/bin/m", "allowed_tools": ["a"],
			  "secret_env": {"TOKEN": "glsa_plaintext_token"}}`,
			"secret_env.TOKEN"},
		"申请可操作权限": {
			`{"id": "m", "name": "M", "transport": "stdio", "command": "/bin/m", "allowed_tools": ["a"], "access": "operate"}`,
			"只支持"},
		"程序路径不是绝对路径": {
			`{"id": "m", "name": "M", "transport": "stdio", "command": "mcp-grafana", "allowed_tools": ["a"]}`,
			"绝对路径"},
		"http 方式没有地址": {
			`{"id": "m", "name": "M", "transport": "http", "allowed_tools": ["a"]}`,
			"不是完整网址"},
		"和主机同名": {
			`{"id": "vm-01", "name": "M", "transport": "stdio", "command": "/bin/m", "allowed_tools": ["a"]}`,
			"重复"},
	}
	for name, c := range cases {
		_, err := Parse(withMCPServer(c.server))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s：应报错且包含 %q，得到 %v", name, c.want, err)
		}
		if err != nil && strings.Contains(err.Error(), "glsa_plaintext_token") {
			t.Errorf("%s：错误信息不应包含明文凭据", name)
		}
	}
}

func TestMiddlewareTypeIsFreeForm(t *testing.T) {
	// 任何项目在用的中间件都可以登记，例如 CloudWatch 没有网址，也不需要内置支持。
	raw := strings.Replace(validJSON, `"middlewares": [`, `"middlewares": [
        {"id": "cloudwatch", "type": "cloudwatch", "name": "CloudWatch"},`, 1)
	if _, err := Parse([]byte(raw)); err != nil {
		t.Fatalf("自定义类型的中间件应能登记: %v", err)
	}
	noURL := strings.Replace(validJSON, `"url": "http://192.0.2.10:9090", `, ``, 1)
	if _, err := Parse([]byte(noURL)); err == nil || !strings.Contains(err.Error(), "prometheus 类型必须填写 url") {
		t.Fatalf("prometheus 没有 url 应报错，得到 %v", err)
	}
}

// secret_headers 的值可以写成 "Bearer <凭据引用>"，凭据里只存令牌；前缀后面仍必须是引用，不能是明文。
func TestSecretHeaderBearerPrefix(t *testing.T) {
	if p, ref := SplitSecretHeader("Bearer file:/var/lib/simpleops-agent/credentials/github-token"); p != "Bearer " || ref != "file:/var/lib/simpleops-agent/credentials/github-token" {
		t.Fatalf("拆分不对：%q %q", p, ref)
	}
	if p, ref := SplitSecretHeader("env:SIMPLEOPS_MCP_TOKEN"); p != "" || ref != "env:SIMPLEOPS_MCP_TOKEN" {
		t.Fatalf("没有前缀时整段是引用：%q %q", p, ref)
	}
	server := MCPServer{ID: "github", Name: "GitHub", Transport: MCPTransportHTTP, URL: "https://api.githubcopilot.com/mcp/readonly",
		SecretHeaders: map[string]string{"Authorization": "Bearer file:/var/lib/simpleops-agent/credentials/github-token"}}
	if problems := ValidateMCPConnection(server); len(problems) != 0 {
		t.Fatalf("Bearer + 引用应该通过：%v", problems)
	}
	if problems := validateMCPServer(server, nil); len(problems) != 1 {
		t.Fatalf("完整校验还要求 allowed_tools，只应有这一个问题：%v", problems)
	}
	server.SecretHeaders["Authorization"] = "Bearer ghp_plaintext"
	if problems := ValidateMCPConnection(server); len(problems) != 1 {
		t.Fatalf("Bearer 后面是明文应该拒绝：%v", problems)
	}
}
