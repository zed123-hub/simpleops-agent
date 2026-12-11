package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
	"github.com/zed123-hub/simpleops-agent/internal/vendordocs"
)

// 联网查官方资料（docs/design/28）：设定只有管理员能看能改；默认关；地址不是 https 的来源存不进去；
// 试查按保存后的目录查，版本号不合法 400、来源里没有这个版本照常 200 带原因；保存记操作日志。
func TestVendorDocsSettings(t *testing.T) {
	// 模拟的官方站点：一个变更记录文件（https）
	mux := http.NewServeMux()
	mux.HandleFunc("/CHANGES", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "Changes with web 1.10.0\n\n    *) Change: TLS 1.0 off.\n\nChanges with web 1.9.2\n\n    *) Bugfix: timeout.\n")
	})
	official := httptest.NewTLSServer(mux)
	defer official.Close()

	inv, err := inventory.Parse([]byte(webhookInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	svc := access.NewService(db, "install-secret")
	if _, err := svc.EnsureRoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	vd, err := vendordocs.New(context.Background(), db, vendordocs.Config{
		GitHubAPI: official.URL, OSVAPI: official.URL, HTTPClient: official.Client(),
		Builtins: []vendordocs.Source{
			{ID: "web", Name: "Web", Changelog: official.URL + "/CHANGES", Heading: `^Changes with web (?P<v>\S+)`},
			{ID: "gone", Name: "Gone", NotesPage: official.URL + "/gone/{version}/"}, // 这个站点上没有，取的时候 404
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(&Handlers{Inventory: inv, Access: svc, VendorDocs: vd})

	_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"SimpleOps"}`)
	admin := out["token"].(string)
	callAs(t, router, admin, http.MethodPost, "/api/v1/users", `{"username":"wangwu","role":"operator","password":"Init-pass1"}`)
	_, out = call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"wangwu","password":"Init-pass1"}`)
	operator := out["token"].(string)
	callAs(t, router, operator, http.MethodPut, "/api/v1/me/password", `{"old_password":"Init-pass1","new_password":"Wangwu-pass-2"}`)

	for _, c := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/settings/vendor-docs", ""},
		{http.MethodPut, "/api/v1/settings/vendor-docs", `{"enabled":true}`},
		{http.MethodPost, "/api/v1/settings/vendor-docs/test", `{"product":"web","from_version":"1.9.0"}`},
	} {
		if code, out := callAs(t, router, operator, c.method, c.path, c.body); code != http.StatusForbidden {
			t.Fatalf("运维不能用 %s %s：%d %v", c.method, c.path, code, out)
		}
	}

	code, out := callAs(t, router, admin, http.MethodGet, "/api/v1/settings/vendor-docs", "")
	if code != http.StatusOK || out["enabled"] != false || out["unattended"] != false || len(out["sources"].([]any)) != 2 {
		t.Fatalf("默认关、目录里有两个来源：%d %v", code, out)
	}

	bad := `{"enabled":true,"custom":[{"id":"mine","name":"Mine","changelog":"http://intranet.example.com/CHANGES"}]}`
	if code, out := callAs(t, router, admin, http.MethodPut, "/api/v1/settings/vendor-docs", bad); code != http.StatusBadRequest {
		t.Fatalf("http 地址的来源要拒绝：%d %v", code, out)
	}
	if code, out := callAs(t, router, admin, http.MethodPut, "/api/v1/settings/vendor-docs", `{"enabled":true,"proxy_url":"http://u:p@proxy.example.com:3128"}`); code != http.StatusBadRequest {
		t.Fatalf("代理地址带账号要拒绝：%d %v", code, out)
	}
	code, out = callAs(t, router, admin, http.MethodPut, "/api/v1/settings/vendor-docs", `{"enabled":true}`)
	if code != http.StatusOK || out["enabled"] != true || out["updated_by"] != "SimpleOps" {
		t.Fatalf("管理员打开总开关：%d %v", code, out)
	}
	if !vd.Available(false) || vd.Available(true) {
		t.Fatal("打开总开关后有人看着的对话能用、无人值守仍不能用")
	}

	if code, out := callAs(t, router, admin, http.MethodPost, "/api/v1/settings/vendor-docs/test", `{"product":"web","from_version":"10.0.0.1"}`); code != http.StatusBadRequest {
		t.Fatalf("像 IP 的版本号要拒绝：%d %v", code, out)
	}
	if code, out := callAs(t, router, admin, http.MethodPost, "/api/v1/settings/vendor-docs/test", `{"product":"nosuch"}`); code != http.StatusBadRequest {
		t.Fatalf("目录里没有的软件：%d %v", code, out)
	}
	code, out = callAs(t, router, admin, http.MethodPost, "/api/v1/settings/vendor-docs/test", `{"product":"web","from_version":"1.9.0","to_version":"1.10.0"}`)
	res, _ := out["result"].(map[string]any)
	if code != http.StatusOK || out["ok"] != true || res == nil || len(res["releases"].([]any)) != 2 {
		t.Fatalf("试查 1.9.0 → 1.10.0 应该取到两个版本：%d %v", code, out)
	}
	code, out = callAs(t, router, admin, http.MethodPost, "/api/v1/settings/vendor-docs/test", `{"product":"web","from_version":"1.10.0","to_version":"3.0.0"}`)
	if res, _ := out["result"].(map[string]any); code != http.StatusOK || res == nil || !strings.Contains(fmt.Sprint(res["notes"]), "没有找到版本 3.0.0") {
		t.Fatalf("来源里没有的目标版本要在说明里讲清楚：%d %v", code, out)
	}
	code, out = callAs(t, router, admin, http.MethodPost, "/api/v1/settings/vendor-docs/test", `{"product":"gone","from_version":"1.0.0"}`)
	if code != http.StatusOK || out["ok"] != false || out["error"] == "" || strings.Contains(fmt.Sprint(out["error"]), "127.0.0.1") {
		t.Fatalf("取不到照常 200 带原因（不带完整地址）：%d %v", code, out)
	}

	_, logs := callAs(t, router, admin, http.MethodGet, "/api/v1/audit-logs?limit=50", "")
	var actions []string
	for _, l := range logs["logs"].([]any) {
		actions = append(actions, l.(map[string]any)["action"].(string))
	}
	if joined := strings.Join(actions, ","); !strings.Contains(joined, "settings.vendor_docs.update") {
		t.Fatalf("保存要记操作日志：%s", joined)
	}
}
