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

// 通知渠道（docs/design/22）：只有管理员能管渠道和改规则；接口不返回地址和密钥；规则只能建在登记过的环境上。
func TestNotifyEndpoints(t *testing.T) {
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
	router := NewRouter(&Handlers{Inventory: inv, Access: svc, Notify: notify.NewService(db, sealer)})

	_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"SimpleOps"}`)
	admin := out["token"].(string)
	callAs(t, router, admin, http.MethodPost, "/api/v1/users", `{"username":"zhaoliu","role":"viewer","password":"Init-pass1"}`)
	_, out = call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"zhaoliu","password":"Init-pass1"}`)
	viewer := out["token"].(string)
	callAs(t, router, viewer, http.MethodPut, "/api/v1/me/password", `{"old_password":"Init-pass1","new_password":"Zhaoliu-pass-2"}`)

	const hook = "https://open.feishu.cn/open-apis/bot/v2/hook/very-secret-token-9f3a"
	body := `{"name":"运维群","kind":"feishu","secret":{"url":"` + hook + `","sign_secret":"sign-secret-77"}}`
	if code, _ := callAs(t, router, viewer, http.MethodPost, "/api/v1/notify/channels", body); code != http.StatusForbidden {
		t.Fatalf("只读账号不能建渠道：%d", code)
	}
	code, ch := callAs(t, router, admin, http.MethodPost, "/api/v1/notify/channels", body)
	if code != http.StatusCreated {
		t.Fatalf("新建渠道：%d %v", code, ch)
	}
	raw, _ := json.Marshal(ch)
	if strings.Contains(string(raw), "very-secret-token") || strings.Contains(string(raw), "sign-secret-77") || ch["secret_hint"] == "" {
		t.Fatalf("返回里不能有地址和密钥：%s", raw)
	}
	if code, out := callAs(t, router, admin, http.MethodPost, "/api/v1/notify/channels",
		`{"name":"错地址","kind":"wecom","secret":{"url":"https://example.com/x"}}`); code != http.StatusBadRequest {
		t.Fatalf("地址不像企业微信的应拒绝：%d %v", code, out)
	}
	code, list := callAs(t, router, admin, http.MethodGet, "/api/v1/notify/channels", "")
	raw, _ = json.Marshal(list)
	if code != http.StatusOK || strings.Contains(string(raw), "very-secret-token") {
		t.Fatalf("列表：%d %s", code, raw)
	}
	if code, _ := callAs(t, router, viewer, http.MethodGet, "/api/v1/notify/channels", ""); code != http.StatusForbidden {
		t.Fatalf("只读账号看不到渠道列表：%d", code)
	}

	// 规则
	id := jsonID(ch)
	rules := `{"project_id":"demo","environment":"dev","rules":[{"channel_id":` + id + `,"events":["incident_new","investigated"]}]}`
	if code, _ := callAs(t, router, viewer, http.MethodPut, "/api/v1/notify/rules", rules); code != http.StatusForbidden {
		t.Fatalf("只读账号不能改规则：%d", code)
	}
	if code, _ := callAs(t, router, admin, http.MethodPut, "/api/v1/notify/rules",
		`{"project_id":"demo","environment":"nope","rules":[]}`); code != http.StatusNotFound {
		t.Fatalf("没登记的环境应返回 404：%d", code)
	}
	code, out = callAs(t, router, admin, http.MethodPut, "/api/v1/notify/rules", rules)
	if code != http.StatusOK {
		t.Fatalf("保存规则：%d %v", code, out)
	}
	code, out = callAs(t, router, viewer, http.MethodGet, "/api/v1/notify/rules?project_id=demo&environment=dev", "")
	plan, _ := out["plan"].(map[string]any)
	events, _ := plan["events"].(map[string]any)
	if code != http.StatusOK || len(out["rules"].([]any)) != 1 || len(events["investigated"].([]any)) != 1 || len(events["resolved"].([]any)) != 0 {
		t.Fatalf("所有人都能看规则和发到哪里：%d %v", code, out)
	}

	// 停用、删除（连带规则）
	if code, out := callAs(t, router, admin, http.MethodPatch, "/api/v1/notify/channels/"+id, `{"enabled":false}`); code != http.StatusOK || out["enabled"] != false {
		t.Fatalf("停用渠道：%d %v", code, out)
	}
	if code, out := callAs(t, router, admin, http.MethodDelete, "/api/v1/notify/channels/"+id, ""); code != http.StatusOK || out["rules_deleted"] != float64(1) {
		t.Fatalf("删除渠道：%d %v", code, out)
	}
	if code, _ := callAs(t, router, admin, http.MethodDelete, "/api/v1/notify/channels/"+id, ""); code != http.StatusNotFound {
		t.Fatalf("删过的渠道应返回 404：%d", code)
	}

	// 操作日志里不能有地址和密钥
	_, logs := callAs(t, router, admin, http.MethodGet, "/api/v1/audit-logs?limit=50", "")
	raw, _ = json.Marshal(logs)
	if !strings.Contains(string(raw), "新建通知渠道「运维群」") || strings.Contains(string(raw), "very-secret-token") || strings.Contains(string(raw), "sign-secret-77") {
		t.Fatalf("操作日志：%s", raw)
	}
}
