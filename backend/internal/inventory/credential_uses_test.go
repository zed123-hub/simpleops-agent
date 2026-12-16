package inventory

import "testing"

// 主机的 credential_ref 和 MCP 接入里“Bearer <引用>”的写法都算在用；没人用的不出现。
func TestCredentialUses(t *testing.T) {
	inv, err := Parse([]byte(`{"version": 1, "projects": [{"id": "demo", "name": "演示", "environments": [
	  {"id": "dev", "name": "开发", "timezone": "UTC",
	   "hosts": [{"id": "vm-01", "name": "一号机", "address": "192.0.2.10",
	     "ssh": {"user": "ro", "auth_method": "private_key", "credential_ref": "file:/c/vm-key", "host_key_fingerprint": "SHA256:abc"}}],
	   "middlewares": [],
	   "mcp_servers": [{"id": "kb", "name": "知识库", "transport": "http", "url": "http://127.0.0.1:18900/mcp",
	     "secret_headers": {"Authorization": "Bearer file:/c/kb-token"}, "allowed_tools": ["search"]}]}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	uses := inv.CredentialUses([]string{"file:/c/vm-key", "file:/c/kb-token", "file:/c/unused"})
	if u := uses["file:/c/vm-key"]; len(u) != 1 || u[0] != (CredentialUse{Scope: "demo/dev", Kind: "host", ID: "vm-01", Name: "一号机"}) {
		t.Fatalf("主机的私钥应算在用：%v", u)
	}
	if u := uses["file:/c/kb-token"]; len(u) != 1 || u[0].Kind != "mcp_server" || u[0].ID != "kb" {
		t.Fatalf("MCP 接入的 Bearer 令牌应算在用：%v", u)
	}
	if _, ok := uses["file:/c/unused"]; ok {
		t.Fatal("没人用的凭据不该出现")
	}
}
