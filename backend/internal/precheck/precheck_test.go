package precheck

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 认证请求头写成“Bearer <引用>”是正常写法（页面勾“前面加 Bearer”就是这样存的），预检不能当成明文报错。
func TestCheckMCPServerAcceptsBearerPrefix(t *testing.T) {
	t.Setenv("SIMPLEOPS_TEST_CHECK_TOKEN", "tok")
	c := &checker{}
	checkMCPServer(c, "demo/dev/kb", inventory.MCPServer{
		ID: "kb", Transport: inventory.MCPTransportHTTP, URL: "http://127.0.0.1:1/mcp", AllowedTools: []string{"search"},
		SecretHeaders: map[string]string{"Authorization": "Bearer env:SIMPLEOPS_TEST_CHECK_TOKEN"},
	}, false)
	if c.failed != 0 {
		t.Fatalf("Bearer 前缀的凭据引用不该算失败（失败 %d 项）", c.failed)
	}

	// 引用指向的凭据不存在时照样报失败。
	c = &checker{}
	checkMCPServer(c, "demo/dev/kb", inventory.MCPServer{
		ID: "kb", Transport: inventory.MCPTransportHTTP, URL: "http://127.0.0.1:1/mcp", AllowedTools: []string{"search"},
		SecretHeaders: map[string]string{"Authorization": "Bearer env:SIMPLEOPS_TEST_CHECK_MISSING"},
	}, false)
	if c.failed != 1 {
		t.Fatalf("凭据不存在应报 1 项失败，实际 %d", c.failed)
	}
}

// 退出码：安装脚本靠它决定要不要继续（数据库不达标就停下）。还没接数据库不算失败。
func TestExitCode(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SIMPLEOPS_TEST_NO_DATABASE", "")
	conf := filepath.Join(dir, "config.yaml")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(conf, "data_dir: "+dir+"\ndatabase:\n  url_ref: env:SIMPLEOPS_TEST_NO_DATABASE\ninventory:\n  path: "+filepath.Join(dir, "inventory.json")+"\n")
	write(filepath.Join(dir, "inventory.json"), `{"version":1,"projects":[{"id":"demo","name":"演示","environments":[{"id":"dev","name":"开发","timezone":"UTC"}]}]}`)

	for name, tc := range map[string]struct {
		args []string
		want int
	}{
		"整套检查":     {[]string{"-config", conf}, 0},
		"只查数据库":    {[]string{"db", "-config", conf}, 0},
		"配置文件不存在":  {[]string{"-config", filepath.Join(dir, "none.yaml")}, 1},
		"数据库：没有配置": {[]string{"db", "-config", filepath.Join(dir, "none.yaml")}, 1},
	} {
		if got := Main(tc.args); got != tc.want {
			t.Errorf("%s：退出码应是 %d，得到 %d", name, tc.want, got)
		}
	}
}
