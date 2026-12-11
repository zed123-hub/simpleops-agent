package inventory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// moveJSON：新装时的样子——这台机器、它上面的 Prometheus 和 Grafana、对应的 MCP 和告警来源都在默认环境里；
// 另有一个真正的项目 shop/prod（里面已经有一台叫 db-01 的机器）。
const moveJSON = `{
  "version": 1,
  "projects": [
    {"id": "default", "name": "默认项目", "environments": [{
      "id": "default", "name": "默认环境", "timezone": "Asia/Tokyo",
      "hosts": [
        {"id": "simpleops-01", "name": "simpleops-01", "address": "127.0.0.1",
         "ssh": {"user": "simpleops_ro", "auth_method": "private_key", "credential_ref": "file:/tmp/k", "host_key_fingerprint": "SHA256:abc"}},
        {"id": "db-01", "name": "db-01", "address": "10.0.0.9",
         "ssh": {"user": "simpleops_ro", "auth_method": "private_key", "credential_ref": "file:/tmp/k", "host_key_fingerprint": "SHA256:def"}}
      ],
      "middlewares": [
        {"id": "prometheus", "type": "prometheus", "name": "Prometheus", "url": "http://127.0.0.1:9090",
         "grafana_link": {"grafana_id": "grafana", "datasource_uid": "prom"}},
        {"id": "grafana", "type": "grafana", "name": "Grafana", "url": "http://127.0.0.1:3000"},
        {"id": "am", "type": "alertmanager", "name": "Alertmanager", "url": "http://127.0.0.1:9093"}
      ],
      "mcp_servers": [
        {"id": "grafana-mcp", "name": "Grafana MCP", "middleware_id": "grafana", "transport": "http",
         "url": "http://127.0.0.1:8000/mcp", "allowed_tools": ["search_dashboards"]}
      ],
      "alert_sources": [
        {"id": "am-hook", "type": "alertmanager", "name": "Alertmanager", "middleware_id": "am", "token_ref": "env:HOOK"}
      ]
    }]},
    {"id": "shop", "name": "商城", "environments": [{
      "id": "prod", "name": "生产", "timezone": "Asia/Tokyo",
      "hosts": [
        {"id": "db-01", "name": "db-01", "address": "10.0.0.9",
         "ssh": {"user": "simpleops_ro", "auth_method": "private_key", "credential_ref": "file:/tmp/k", "host_key_fingerprint": "SHA256:def"}}
      ],
      "middlewares": []
    }]}
  ]
}`

func newMoveEditor(t *testing.T) (*Editor, *Inventory, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "inventory.json")
	if err := os.WriteFile(path, []byte(moveJSON), 0o640); err != nil {
		t.Fatal(err)
	}
	inv, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return NewEditor(inv, path, nil), inv, path
}

// 整体搬走：服务器 + 勾选的中间件、MCP、告警来源一起到 shop/prod，原环境里留下没勾的，文件里也是新的样子。
func TestMoveHostWithRelatedResources(t *testing.T) {
	editor, inv, path := newMoveEditor(t)
	result, err := editor.Move(Move{
		FromProject: "default", FromEnv: "default", ToProject: "shop", ToEnv: "prod",
		HostID: "simpleops-01", Middlewares: []string{"prometheus", "grafana", "am"},
		MCPServers: []string{"grafana-mcp"}, AlertSources: []string{"am-hook"},
	})
	if err != nil {
		t.Fatalf("搬迁失败：%v", err)
	}
	if len(result.Moved) != 6 {
		t.Fatalf("应该搬了 6 样，实际 %v", result.Moved)
	}
	if got := result.AlertSourceURL["am-hook"]; got != "/api/v1/alerts/shop/prod/am-hook" {
		t.Fatalf("告警来源的新推送地址不对：%q", got)
	}

	prod := Scope{ProjectID: "shop", Environment: "prod"}
	def := Scope{ProjectID: "default", Environment: "default"}
	for _, reloaded := range []*Inventory{inv, mustLoad(t, path)} {
		if _, err := reloaded.Host(prod, "simpleops-01"); err != nil {
			t.Fatalf("服务器应该在新环境里：%v", err)
		}
		if _, err := reloaded.Host(def, "simpleops-01"); err == nil {
			t.Fatal("原环境里不应该再有这台服务器")
		}
		if _, err := reloaded.Host(def, "db-01"); err != nil {
			t.Fatal("没勾的服务器应该留在原环境")
		}
		if _, err := reloaded.Prometheus(prod, ""); err != nil {
			t.Fatalf("Prometheus 应该跟着到新环境：%v", err)
		}
	}
}

// 有问题时一样都不动：文件不变、内存里的登记不变，并且一次列出全部问题。
func TestMoveRejectsAndKeepsEverything(t *testing.T) {
	editor, inv, path := newMoveEditor(t)
	before, _ := os.ReadFile(path)

	cases := []struct {
		name string
		move Move
		want []string
	}{
		{"同名", Move{FromProject: "default", FromEnv: "default", ToProject: "shop", ToEnv: "prod", HostID: "db-01"},
			[]string{"已经有叫 \"db-01\""}},
		{"关联断开：搬 MCP 不搬它的中间件", Move{FromProject: "default", FromEnv: "default", ToProject: "shop", ToEnv: "prod",
			HostID: "simpleops-01", MCPServers: []string{"grafana-mcp"}}, []string{"关联着中间件 \"grafana\""}},
		{"关联断开：中间件搬走、留下的告警来源还连着它", Move{FromProject: "default", FromEnv: "default", ToProject: "shop", ToEnv: "prod",
			HostID: "simpleops-01", Middlewares: []string{"am"}}, []string{"留下的告警来源 \"am-hook\""}},
		{"grafana_link 断开", Move{FromProject: "default", FromEnv: "default", ToProject: "shop", ToEnv: "prod",
			HostID: "simpleops-01", Middlewares: []string{"prometheus"}}, []string{"中间件 \"prometheus\" 关联着中间件 \"grafana\""}},
		{"不存在的", Move{FromProject: "default", FromEnv: "default", ToProject: "shop", ToEnv: "prod",
			HostID: "nope", Middlewares: []string{"nope-mw"}}, []string{"没有主机 \"nope\"", "没有中间件 \"nope-mw\""}},
		{"同一个环境", Move{FromProject: "default", FromEnv: "default", ToProject: "default", ToEnv: "default", HostID: "simpleops-01"},
			[]string{"同一个"}},
		{"目标环境不存在", Move{FromProject: "default", FromEnv: "default", ToProject: "shop", ToEnv: "stg", HostID: "simpleops-01"},
			[]string{"没有环境 \"stg\""}},
	}
	for _, tc := range cases {
		_, err := editor.Move(tc.move)
		var verr *ValidationError
		if !errors.As(err, &verr) {
			t.Fatalf("%s：应该返回校验错误，得到 %v", tc.name, err)
		}
		joined := strings.Join(verr.Problems, "\n")
		for _, want := range tc.want {
			if !strings.Contains(joined, want) {
				t.Fatalf("%s：问题里应该有 %q，实际：%s", tc.name, want, joined)
			}
		}
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("搬迁失败时文件不能变")
	}
	if _, err := inv.Host(Scope{ProjectID: "default", Environment: "default"}, "simpleops-01"); err != nil {
		t.Fatal("搬迁失败时内存里的登记不能变")
	}
}

func mustLoad(t *testing.T, path string) *Inventory {
	t.Helper()
	inv, err := Load(path)
	if err != nil {
		t.Fatalf("保存后的文件应能重新加载：%v", err)
	}
	return inv
}
