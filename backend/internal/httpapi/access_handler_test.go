package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// callAs 带着令牌发请求。
func callAs(t *testing.T, router http.Handler, token, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// 根账号登录（不用改密码）→ 建运维账号 → 运维账号第一次登录必须先改密码 → 看不到用户管理、也改不了管理员设置。
func TestLoginAndUserManagementEndpoints(t *testing.T) {
	inv, err := inventory.Parse([]byte(webhookInventory))
	if err != nil {
		t.Fatal(err)
	}
	svc := access.NewService(storagetest.Gorm(t), "install-secret")
	if _, err := svc.EnsureRoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	router := NewRouter(&Handlers{Inventory: inv, Access: svc})

	if code, _ := callAs(t, router, "", http.MethodGet, "/api/v1/me", ""); code != http.StatusUnauthorized {
		t.Fatalf("没登录应该 401，得到 %d", code)
	}
	if code, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"wrong"}`); code != http.StatusUnauthorized {
		t.Fatalf("密码错误应该 401：%d %v", code, out)
	}
	code, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"SimpleOps"}`)
	if code != http.StatusOK {
		t.Fatalf("根账号登录：%d %v", code, out)
	}
	rootToken := out["token"].(string)
	if me := out["me"].(map[string]any); me["root"] != true || me["must_change_password"] != false || me["root_default_password"] != true {
		t.Fatalf("登录结果应该说明是根账号、不要求改密码、还在用初始密码（页面马上显示红条）：%v", me)
	}
	if code, out := callAs(t, router, rootToken, http.MethodGet, "/api/v1/users", ""); code != http.StatusOK {
		t.Fatalf("根账号直接就能管理用户：%d %v", code, out)
	}
	// 根账号还在用初始密码：GET /me 带上 root_default_password，页面顶部显示红色提醒。
	if code, out := callAs(t, router, rootToken, http.MethodGet, "/api/v1/me", ""); code != http.StatusOK || out["root_default_password"] != true {
		t.Fatalf("根账号用初始密码时应提醒：%d %v", code, out)
	}

	// 根账号建一个运维账号。
	if code, out := callAs(t, router, rootToken, http.MethodPost, "/api/v1/users",
		`{"username":"lisi","display_name":"李四","role":"operator","password":"Init-pass1"}`); code != http.StatusCreated {
		t.Fatalf("新建账号：%d %v", code, out)
	}
	_, out = call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"lisi","password":"Init-pass1"}`)
	opToken := out["token"].(string)
	// 改初始密码之前，除了看自己、改密码、退出，其它接口都不能用。
	if code, out := callAs(t, router, opToken, http.MethodGet, "/api/v1/conversations", ""); code != http.StatusForbidden || out["code"] != "must_change_password" {
		t.Fatalf("没改初始密码时应该拦住：%d %v", code, out)
	}
	if code, out := callAs(t, router, opToken, http.MethodGet, "/api/v1/me", ""); code != http.StatusOK || out["must_change_password"] != true {
		t.Fatalf("没改初始密码时也能看自己：%d %v", code, out)
	}
	if code, out := callAs(t, router, opToken, http.MethodPut, "/api/v1/me/password",
		`{"old_password":"Init-pass1","new_password":"Lisi-pass-2"}`); code != http.StatusOK || out["must_change_password"] != false {
		t.Fatalf("改密码：%d %v", code, out)
	}
	if code, out := callAs(t, router, opToken, http.MethodGet, "/api/v1/me", ""); code != http.StatusOK || out["role"] != "operator" || out["root"] != false || out["root_default_password"] != nil {
		t.Fatalf("运维账号（管不了根账号密码，不提醒）：%d %v", code, out)
	}
	if code, _ := callAs(t, router, opToken, http.MethodGet, "/api/v1/users", ""); code != http.StatusForbidden {
		t.Fatalf("只有根账号能管理用户，得到 %d", code)
	}
	if code, _ := callAs(t, router, opToken, http.MethodGet, "/api/v1/audit-logs", ""); code != http.StatusForbidden {
		t.Fatalf("运维不能看管理员才能看的操作日志，得到 %d", code)
	}
	// 安装令牌（脚本用）是管理员，但不能管理用户。
	if code, _ := callAs(t, router, "install-secret", http.MethodGet, "/api/v1/audit-logs", ""); code != http.StatusOK {
		t.Fatalf("安装令牌应该能调用管理员接口，得到 %d", code)
	}
	if code, _ := callAs(t, router, "install-secret", http.MethodGet, "/api/v1/users", ""); code != http.StatusForbidden {
		t.Fatalf("安装令牌不能管理用户，得到 %d", code)
	}

	// 退出登录后令牌作废。
	if code, _ := callAs(t, router, opToken, http.MethodPost, "/api/v1/auth/logout", ""); code != http.StatusNoContent {
		t.Fatalf("退出登录应该 204，得到 %d", code)
	}
	if code, _ := callAs(t, router, opToken, http.MethodGet, "/api/v1/me", ""); code != http.StatusUnauthorized {
		t.Fatalf("退出后应该 401，得到 %d", code)
	}
	// 操作日志记下了登录和用户管理。
	_, out = callAs(t, router, rootToken, http.MethodGet, "/api/v1/audit-logs", "")
	var actions []string
	for _, l := range out["logs"].([]any) {
		actions = append(actions, l.(map[string]any)["action"].(string))
	}
	joined := strings.Join(actions, ",")
	for _, want := range []string{"auth.login", "auth.password.change", "access.user.create"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("操作日志里应该有 %s：%s", want, joined)
		}
	}

	// 根账号改掉初始密码：响应里不再带 root_default_password，页面顶部的红条随之消失。
	if code, out := callAs(t, router, rootToken, http.MethodPut, "/api/v1/me/password",
		`{"old_password":"SimpleOps","new_password":"Root-pass-2026"}`); code != http.StatusOK || out["root_default_password"] != nil {
		t.Fatalf("改完初始密码不该再提醒：%d %v", code, out)
	}
}
