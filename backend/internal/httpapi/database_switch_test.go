package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/dbswitch"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// 更换数据库地址：只有根账号能测试和切换（管理员只能看）；要手输库名、再输根账号密码；
// 根账号还是初始密码时不让换；切换期间不接新提问；开始切换写操作日志，然后重启。
func TestDatabaseSwitchEndpoints(t *testing.T) {
	ctx := context.Background()
	inv, err := inventory.Parse([]byte(webhookInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Open(t)
	svc := access.NewService(db.Gorm, "install-secret")
	if _, err := svc.EnsureRoot(ctx); err != nil {
		t.Fatal(err)
	}
	store, err := dbswitch.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	restarted := make(chan struct{}, 1)
	sw := &dbswitch.Switcher{
		Store: store, DB: db, Addr: dbswitch.Address{Install: true, Target: db.Target},
		Install: func() (string, error) { return "postgres://inst@127.0.0.1:5432/simpleops", nil },
		Restart: func() { restarted <- struct{}{} },
	}
	router := NewRouter(&Handlers{Inventory: inv, Access: svc, DBSwitch: sw})

	_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"SimpleOps"}`)
	rootToken := out["token"].(string)
	callAs(t, router, rootToken, http.MethodPost, "/api/v1/users", `{"username":"wang","role":"admin","password":"Init-pass1"}`)
	_, out = call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"wang","password":"Init-pass1"}`)
	adminToken := out["token"].(string)
	callAs(t, router, adminToken, http.MethodPut, "/api/v1/me/password", `{"old_password":"Init-pass1","new_password":"Wang-pass-2"}`)

	newURL := storagetest.EmptySchemaURL(t)
	body := func(extra string) string {
		return `{"url":` + jsonString(newURL) + extra + `}`
	}

	// 管理员：能看存储位置，不能测试、不能切换。
	if code, out := callAs(t, router, adminToken, http.MethodGet, "/api/v1/database/switch", ""); code != http.StatusOK || out["source"] != "install" {
		t.Fatalf("管理员能看存储位置：%d %v", code, out)
	}
	if code, out := callAs(t, router, adminToken, http.MethodPost, "/api/v1/database/test", body("")); code != http.StatusForbidden ||
		!strings.Contains(out["error"].(string), "根账号") {
		t.Fatalf("管理员不能测试：%d %v", code, out)
	}

	// 根账号测试：空库，能换。
	code, out := callAs(t, router, rootToken, http.MethodPost, "/api/v1/database/test", body(""))
	if code != http.StatusOK || out["ok"] != true || out["contents"].(map[string]any)["kind"] != "empty" {
		t.Fatalf("测试空库：%d %v", code, out)
	}
	database := out["database"].(string)

	// 库名对不上、根账号密码不对、根账号还是初始密码，都不换。
	if code, out := callAs(t, router, rootToken, http.MethodPost, "/api/v1/database/switch",
		body(`,"confirm_database":"wrong","root_password":"SimpleOps"`)); code != http.StatusBadRequest || !strings.Contains(out["error"].(string), "库名") {
		t.Fatalf("库名对不上：%d %v", code, out)
	}
	if code, out := callAs(t, router, rootToken, http.MethodPost, "/api/v1/database/switch",
		body(`,"confirm_database":`+jsonString(database)+`,"root_password":"nope"`)); code != http.StatusForbidden {
		t.Fatalf("根账号密码不对：%d %v", code, out)
	}
	if code, out := callAs(t, router, rootToken, http.MethodPost, "/api/v1/database/switch",
		body(`,"confirm_database":`+jsonString(database)+`,"root_password":"SimpleOps"`)); code != http.StatusConflict ||
		!strings.Contains(out["error"].(string), "初始密码") {
		t.Fatalf("根账号还是初始密码时不让换：%d %v", code, out)
	}

	// 改掉根账号密码后可以换：返回 202，随即重启（没有正在进行的工作），trial 已记下。
	callAs(t, router, rootToken, http.MethodPut, "/api/v1/me/password", `{"old_password":"SimpleOps","new_password":"Root-pass-9"}`)
	code, out = callAs(t, router, rootToken, http.MethodPost, "/api/v1/database/switch",
		body(`,"confirm_database":`+jsonString(database)+`,"root_password":"Root-pass-9"`))
	if code != http.StatusAccepted {
		t.Fatalf("切换：%d %v", code, out)
	}
	select {
	case <-restarted:
	case <-time.After(5 * time.Second):
		t.Fatal("应该重启")
	}
	st, _ := store.Load()
	if st.Trial == nil || st.Trial.By != "SimpleOps" || st.Trial.Kind != dbswitch.KindSwitch {
		t.Fatalf("重启前要记下 trial：%+v", st.Trial)
	}
	// 切换期间不接新提问。
	if code, out := callAs(t, router, rootToken, http.MethodPost, "/api/v1/conversations/1/messages", `{"content":"hi"}`); code != http.StatusServiceUnavailable {
		t.Fatalf("切换期间提问应该 503：%d %v", code, out)
	}
	logs, _ := svc.ListLogs(ctx, access.LogFilter{})
	found := false
	for _, l := range logs {
		if l.Action == "database.switch.start" && strings.Contains(l.Summary, db.Target) {
			found = true
			if strings.Contains(string(l.Detail), "password") {
				t.Fatalf("操作日志里不能有密码：%s", l.Detail)
			}
		}
		if l.Action == "database.test.create" {
			t.Fatalf("测试不记操作日志：%+v", l)
		}
	}
	if !found {
		t.Fatalf("开始切换要写操作日志：%+v", logs)
	}
}

func jsonString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}
