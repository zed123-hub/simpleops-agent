package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/incident"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/skill"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
	"github.com/zed123-hub/simpleops-agent/internal/task"
)

// 推送入口只有管理员能建删、运维能看；令牌只返回一次；推送不用登录但要令牌，入口不存在和令牌不对一样 401；
// 维护静默所有人能看、运维能建能提前结束；每步记操作日志（不记令牌）。
func TestEventTaskEndpoints(t *testing.T) {
	inv, err := inventory.Parse([]byte(webhookInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	svc := access.NewService(db, "install-secret")
	if _, err := svc.EnsureRoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	tasks := task.NewService(db, inv, nil, nil, skill.NewService(db), task.Config{Queue: jobs.NewPGQueue(db)})
	incidents := incident.NewService(db, inv, nil, nil, incident.Config{})
	router := NewRouter(&Handlers{Inventory: inv, Access: svc, Tasks: tasks, Incidents: incidents})

	_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"SimpleOps"}`)
	admin := out["token"].(string)
	login := func(name, role string) string {
		callAs(t, router, admin, http.MethodPost, "/api/v1/users", `{"username":"`+name+`","role":"`+role+`","password":"Init-pass1"}`)
		_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"`+name+`","password":"Init-pass1"}`)
		token := out["token"].(string)
		callAs(t, router, token, http.MethodPut, "/api/v1/me/password", `{"old_password":"Init-pass1","new_password":"`+name+`-Pass-2"}`)
		return token
	}
	viewer, op := login("zhaoliu", "viewer"), login("lisi", "operator")

	// —— 推送入口 ——
	hookBody := `{"project_id":"demo","environment":"dev","hook_id":"deploy","name":"发布 storefront"}`
	if code, _ := callAs(t, router, op, http.MethodPost, "/api/v1/task-hooks", hookBody); code != http.StatusForbidden {
		t.Fatalf("运维不能建推送入口：%d", code)
	}
	code, out := callAs(t, router, admin, http.MethodPost, "/api/v1/task-hooks", hookBody)
	token, _ := out["token"].(string)
	if code != http.StatusCreated || !strings.HasPrefix(token, "sohk_") || out["path"] != "/api/v1/task-hooks/demo/dev/deploy" {
		t.Fatalf("管理员建推送入口，令牌只返回这一次：%d %v", code, out)
	}
	if code, _ := callAs(t, router, viewer, http.MethodGet, "/api/v1/task-hooks?project_id=demo&environment=dev", ""); code != http.StatusForbidden {
		t.Fatalf("只读账号看不到推送入口：%d", code)
	}
	code, out = callAs(t, router, op, http.MethodGet, "/api/v1/task-hooks?project_id=demo&environment=dev", "")
	hooks := out["hooks"].([]any)
	if code != http.StatusOK || len(hooks) != 1 || strings.Contains(strings.ToLower(jsonText(out)), "token_hash") || strings.Contains(jsonText(out), token) {
		t.Fatalf("运维能看推送入口，看不到令牌：%d %v", code, out)
	}

	push := func(path, token, body string) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	job := `{"job":"deploy storefront","status":"failed","message":"镜像拉取失败"}`
	if c := push("/api/v1/task-hooks/demo/dev/deploy", "", job); c != http.StatusUnauthorized {
		t.Errorf("没带令牌应 401：%d", c)
	}
	if c := push("/api/v1/task-hooks/demo/dev/deploy", "sohk_wrong", job); c != http.StatusUnauthorized {
		t.Errorf("令牌不对应 401：%d", c)
	}
	if c := push("/api/v1/task-hooks/demo/dev/nope", token, job); c != http.StatusUnauthorized {
		t.Errorf("入口不存在也是 401（不让人试出有哪些入口）：%d", c)
	}
	if c := push("/api/v1/task-hooks/demo/dev/deploy", token, `not json`); c != http.StatusBadRequest {
		t.Errorf("不是 JSON 应 400：%d", c)
	}
	if c := push("/api/v1/task-hooks/demo/dev/deploy", token, job); c != http.StatusAccepted {
		t.Errorf("令牌对了应 202：%d", c)
	}
	id := jsonText(hooks[0].(map[string]any)["id"])
	if code, _ := callAs(t, router, op, http.MethodDelete, "/api/v1/task-hooks/"+id, ""); code != http.StatusForbidden {
		t.Fatalf("运维不能删推送入口：%d", code)
	}
	if code, _ := callAs(t, router, admin, http.MethodDelete, "/api/v1/task-hooks/"+id, ""); code != http.StatusNoContent {
		t.Fatalf("管理员删推送入口：%d", code)
	}

	// —— 维护静默 ——
	silence := `{"project_id":"demo","environment":"dev","matchers":[{"name":"alertname","value":"DemoHostCPUHigh"}],
		"reason":"storefront 发布","duration_minutes":60}`
	if code, _ := callAs(t, router, viewer, http.MethodPost, "/api/v1/silences", silence); code != http.StatusForbidden {
		t.Fatalf("只读账号不能设静默：%d", code)
	}
	if code, out := callAs(t, router, op, http.MethodPost, "/api/v1/silences", `{"project_id":"demo","environment":"dev","matchers":[{"name":"alertname","value":"*"}],"reason":"x 发布","duration_minutes":60}`); code != http.StatusBadRequest {
		t.Fatalf("条件全是 * 应 400：%d %v", code, out)
	}
	code, out = callAs(t, router, op, http.MethodPost, "/api/v1/silences", silence)
	if code != http.StatusCreated || out["state"] != "active" {
		t.Fatalf("运维设静默：%d %v", code, out)
	}
	sid := jsonText(out["id"])
	code, out = callAs(t, router, viewer, http.MethodGet, "/api/v1/silences?project_id=demo&environment=dev", "")
	if code != http.StatusOK || len(out["silences"].([]any)) != 1 {
		t.Fatalf("所有人能看静默：%d %v", code, out)
	}
	code, out = callAs(t, router, op, http.MethodPost, "/api/v1/silences/"+sid+"/cancel", "")
	if code != http.StatusOK || out["state"] != "cancelled" {
		t.Fatalf("运维提前结束静默：%d %v", code, out)
	}
	if code, _ := callAs(t, router, op, http.MethodPost, "/api/v1/silences/"+sid+"/cancel", ""); code != http.StatusBadRequest {
		t.Fatalf("已经结束的再结束应 400：%d", code)
	}
	if code, _ := callAs(t, router, op, http.MethodPost, "/api/v1/silences/999/cancel", ""); code != http.StatusNotFound {
		t.Fatalf("不存在的静默应 404：%d", code)
	}

	var entries []access.Entry
	db.Where("action LIKE 'task_hook.%' OR action LIKE 'silence.%'").Order("id").Find(&entries)
	var actions []string
	for _, e := range entries {
		actions = append(actions, e.Action)
		if strings.Contains(e.Summary, token) || strings.Contains(string(e.Detail), token) {
			t.Errorf("操作日志不能记令牌：%+v", e)
		}
	}
	if strings.Join(actions, ",") != "task_hook.create,task_hook.delete,silence.create,silence.cancel" {
		t.Errorf("操作日志不对：%v", actions)
	}
}

// jsonText 把值写成 JSON 文本（数字 3 → "3"）。
func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
