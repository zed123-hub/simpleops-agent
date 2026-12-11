package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// 会话按账号分开：别人看不到、打不开；提问在后台进行，问完没有进行中的回答；安装令牌能看全部。
// 登录失败、退出登录记进操作日志。
func TestConversationEndpointsPerUser(t *testing.T) {
	inv, err := inventory.Parse([]byte(webhookInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	svc := access.NewService(db, "install-secret")
	if _, err := svc.EnsureRoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	runner := agent.NewRunner(agent.FixedModel(agent.NewDemoModel(), "demo"), false)
	chatService := chat.NewService(db, inv, runner, tools.Deps{Inventory: inv}, chat.Options{}, agent.Limits{}, chat.Settings{})
	router := NewRouter(&Handlers{Inventory: inv, Access: svc, Chat: chatService})

	login := func(user, pass string) string {
		code, out := call(t, router, http.MethodPost, "/api/v1/auth/login", fmt.Sprintf(`{"username":%q,"password":%q}`, user, pass))
		if code != http.StatusOK {
			t.Fatalf("%s 登录失败：%d %v", user, code, out)
		}
		return out["token"].(string)
	}
	rootToken := login("SimpleOps", "SimpleOps")
	callAs(t, router, rootToken, http.MethodPost, "/api/v1/users", `{"username":"lisi","role":"viewer","password":"Init-pass1"}`)
	lisi := login("lisi", "Init-pass1")
	callAs(t, router, lisi, http.MethodPut, "/api/v1/me/password", `{"old_password":"Init-pass1","new_password":"Lisi-pass-2"}`)

	code, out := callAs(t, router, rootToken, http.MethodPost, "/api/v1/conversations", `{"project_id":"demo","environment":"dev"}`)
	if code != http.StatusCreated {
		t.Fatalf("新建会话：%d %v", code, out)
	}
	convPath := fmt.Sprintf("/api/v1/conversations/%v", out["id"])

	// 别人看不到、打不开。
	if _, out := callAs(t, router, lisi, http.MethodGet, "/api/v1/conversations?project_id=demo&environment=dev", ""); len(out["conversations"].([]any)) != 0 {
		t.Fatalf("别人不应看到根账号的会话：%v", out)
	}
	if code, _ := callAs(t, router, lisi, http.MethodGet, convPath+"/messages", ""); code != http.StatusNotFound {
		t.Fatalf("别人打开应 404，得到 %d", code)
	}
	if code, _ := callAs(t, router, lisi, http.MethodPost, convPath+"/messages", `{"content":"你好"}`); code != http.StatusNotFound {
		t.Fatalf("别人提问应 404，得到 %d", code)
	}

	// 主人提问：SSE 推送到 done 为止。
	req := httptest.NewRequest(http.MethodPost, convPath+"/messages", strings.NewReader(`{"content":"你好"}`))
	req.Header.Set("Authorization", "Bearer "+rootToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if body := rec.Body.String(); !strings.Contains(body, "event: started") || !strings.Contains(body, "event: done") {
		t.Fatalf("应推送 started 和 done，得到 %s", body)
	}
	chatService.Wait(5e9)
	if _, out := callAs(t, router, rootToken, http.MethodGet, convPath+"/messages", ""); len(out["messages"].([]any)) != 2 || out["turn"] != nil {
		t.Fatalf("应有一问一答、没有进行中的回答：%v", out)
	}
	if code, out := callAs(t, router, rootToken, http.MethodGet, convPath+"/turn/events", ""); code != http.StatusNotFound || out["code"] != "no_turn" {
		t.Fatalf("没有进行中的回答时订阅应 404 no_turn：%d %v", code, out)
	}
	if code, out := callAs(t, router, rootToken, http.MethodPost, convPath+"/turn/stop", ""); code != http.StatusNotFound || out["code"] != "no_turn" {
		t.Fatalf("没有进行中的回答时停止应 404 no_turn：%d %v", code, out)
	}
	if _, out := callAs(t, router, "install-secret", http.MethodGet, "/api/v1/conversations?project_id=demo&environment=dev", ""); len(out["conversations"].([]any)) != 1 {
		t.Fatalf("安装令牌应能看到全部会话：%v", out)
	}

	// 登录失败（密码错误、用户名不存在）和退出登录记进操作日志；不存在的用户名不记原文。
	call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"lisi","password":"wrong-pass"}`)
	call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"my-secret-typo","password":"x"}`)
	callAs(t, router, lisi, http.MethodPost, "/api/v1/auth/logout", "")
	_, out = callAs(t, router, rootToken, http.MethodGet, "/api/v1/audit-logs?action=auth.", "")
	var lines []string
	for _, l := range out["logs"].([]any) {
		m := l.(map[string]any)
		lines = append(lines, fmt.Sprintf("%s|%s|%s", m["action"], m["actor"], m["summary"]))
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"auth.login.failed|lisi|登录失败：用户名或密码不对", "auth.login.failed|（不存在的用户名）|登录失败：用户名不存在", "auth.logout|lisi|退出登录"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("操作日志里应有 %q：\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "my-secret-typo") {
		t.Fatal("不存在的用户名不应原样记进操作日志")
	}
}
