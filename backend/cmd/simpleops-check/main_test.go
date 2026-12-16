package main

import (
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
