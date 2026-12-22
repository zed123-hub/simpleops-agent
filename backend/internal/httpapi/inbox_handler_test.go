package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// 网页提醒（docs/design/30）：所有登录的人都能看铃铛，已读各管各的；
// 任务的可选渠道只给名字和种类（不含地址）；内置渠道不能删。
func TestInboxEndpoints(t *testing.T) {
	inv, err := inventory.Parse([]byte(webhookInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	svc := access.NewService(db, "install-secret")
	if _, err := svc.EnsureRoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	sealer, err := secretbox.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	notifier := notify.NewService(db, sealer)
	router := NewRouter(&Handlers{Inventory: inv, Access: svc, Notify: notifier})

	_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"SimpleOps"}`)
	admin := out["token"].(string)
	login := func(name, role string) string {
		callAs(t, router, admin, http.MethodPost, "/api/v1/users", `{"username":"`+name+`","role":"`+role+`","password":"Init-pass1"}`)
		_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"`+name+`","password":"Init-pass1"}`)
		token := out["token"].(string)
		callAs(t, router, token, http.MethodPut, "/api/v1/me/password", `{"old_password":"Init-pass1","new_password":"`+name+`-Pass-2"}`)
		return token
	}
	viewer := login("zhaoliu", "viewer")
	ops := login("wangwu", "operator")

	// 可选渠道：只有名字和种类（任务详情里显示发到哪里，只读账号也能看）
	code, choices := callAs(t, router, viewer, http.MethodGet, "/api/v1/notify/choices", "")
	raw, _ := json.Marshal(choices)
	if code != http.StatusOK || !strings.Contains(string(raw), `"kind":"inbox"`) || strings.Contains(string(raw), "secret_hint") {
		t.Fatalf("看可选渠道：%d %s", code, raw)
	}
	inboxID := jsonID(choices["channels"].([]any)[0].(map[string]any))
	if code, _ := callAs(t, router, admin, http.MethodDelete, "/api/v1/notify/channels/"+inboxID, ""); code != http.StatusBadRequest {
		t.Fatalf("内置的网页提醒不能删：%d", code)
	}

	// 管理员点“发测试消息”：铃铛里多一条，只读账号也看得到
	if code, out := callAs(t, router, admin, http.MethodPost, "/api/v1/notify/channels/test", `{"id":`+inboxID+`}`); code != http.StatusOK || out["ok"] != true {
		t.Fatalf("网页提醒发测试消息：%d %v", code, out)
	}
	code, st := callAs(t, router, viewer, http.MethodGet, "/api/v1/inbox/status", "")
	if code != http.StatusOK || st["unread"].(float64) != 1 {
		t.Fatalf("只读账号也有 1 条未读：%d %v", code, st)
	}
	code, page := callAs(t, router, viewer, http.MethodGet, "/api/v1/inbox?limit=10", "")
	msgs := page["messages"].([]any)
	if code != http.StatusOK || len(msgs) != 1 || msgs[0].(map[string]any)["title"] != "测试消息" || msgs[0].(map[string]any)["read"] != false {
		t.Fatalf("铃铛列表：%d %v", code, page)
	}
	id := jsonID(msgs[0].(map[string]any))
	if code, out := callAs(t, router, viewer, http.MethodPost, "/api/v1/inbox/read", `{"ids":[`+id+`]}`); code != http.StatusOK || out["unread"].(float64) != 0 {
		t.Fatalf("点开后没有未读：%d %v", code, out)
	}
	if _, st := callAs(t, router, ops, http.MethodGet, "/api/v1/inbox/status", ""); st["unread"].(float64) != 1 {
		t.Fatalf("别人读过不影响自己的未读：%v", st)
	}
	if code, out := callAs(t, router, ops, http.MethodPost, "/api/v1/inbox/read", `{"all":true}`); code != http.StatusOK || out["unread"].(float64) != 0 {
		t.Fatalf("全部标为已读：%d %v", code, out)
	}

	// 只给一个人的提醒（追问答完了）：别的账号看不到，管理员也不例外；收件人是谁不放进接口
	if left, err := notifier.Remind(context.Background(), "demo", "dev", "wangwu", notify.Message{Event: notify.EventAnswered, Title: "只给王五"}); err != nil || !left {
		t.Fatalf("应留下一条：%v %v", left, err)
	}
	for who, token := range map[string]string{"zhaoliu": viewer, "SimpleOps": admin} {
		_, page := callAs(t, router, token, http.MethodGet, "/api/v1/inbox", "")
		if raw, _ := json.Marshal(page); strings.Contains(string(raw), "只给王五") {
			t.Fatalf("%s 不该看到只给别人的提醒：%s", who, raw)
		}
	}
	_, page = callAs(t, router, ops, http.MethodGet, "/api/v1/inbox", "")
	raw, _ = json.Marshal(page)
	if page["unread"].(float64) != 1 || !strings.Contains(string(raw), "只给王五") || strings.Contains(string(raw), "recipient") {
		t.Fatalf("本人应看到、是未读：%s", raw)
	}
}
