package httpapi

import (
	"context"
	"encoding/json"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/incident"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

const webhookInventory = `{
  "version": 1,
  "projects": [{"id": "demo", "name": "演示项目", "environments": [{
    "id": "dev", "name": "开发环境", "timezone": "Asia/Tokyo",
    "hosts": [{"id": "vm-01", "name": "虚拟机", "address": "127.0.0.1",
      "ssh": {"user": "simpleops_ro", "auth_method": "password", "credential_ref": "env:NOT_SET",
              "insecure_skip_host_key_check": true}}],
    "alert_sources": [{"id": "am", "type": "alertmanager", "name": "演示 Alertmanager",
                       "token_ref": "env:TEST_WEBHOOK_TOKEN", "auto_investigate": false}]
  }]}]}`

const webhookBody = `{"version":"4","status":"firing","alerts":[{"status":"firing",
  "labels":{"alertname":"DemoHostCPUHigh","instance":"localhost:9100","severity":"warning"},
  "annotations":{"summary":"主机 CPU 使用率超过 90%"},"startsAt":"2026-12-08T01:00:00Z","fingerprint":"abc"}]}`

func newWebhookRouter(t *testing.T) http.Handler {
	t.Helper()
	t.Setenv("TEST_WEBHOOK_TOKEN", "hook-secret")
	inv, err := inventory.Parse([]byte(webhookInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	// 这个来源不自动调查，所以不需要真的对话服务。
	incidents := incident.NewService(db, inv, nil, nil, incident.Config{})
	return NewRouter(&Handlers{Inventory: inv, Incidents: incidents, Access: access.NewService(db, "web-token")})
}

func postAlert(router http.Handler, path, auth, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestReceiveAlerts(t *testing.T) {
	router := newWebhookRouter(t)
	path := "/api/v1/alerts/demo/dev/am"

	cases := []struct {
		name, path, auth, body string
		want                   int
	}{
		{"没带令牌", path, "", webhookBody, http.StatusUnauthorized},
		{"令牌错误", path, "Bearer wrong", webhookBody, http.StatusUnauthorized},
		{"网页令牌不能代替告警令牌", path, "Bearer web-token", webhookBody, http.StatusUnauthorized},
		{"没有这个来源", "/api/v1/alerts/demo/dev/nope", "Bearer hook-secret", webhookBody, http.StatusNotFound},
		{"格式错误", path, "Bearer hook-secret", `{"alerts": "x"}`, http.StatusBadRequest},
		{"正常（Bearer）", path, "Bearer hook-secret", webhookBody, http.StatusAccepted},
		{"正常（Basic 认证，令牌当密码）", path, "Basic " + basic("alertmanager", "hook-secret"), webhookBody, http.StatusAccepted},
	}
	for _, tc := range cases {
		rec := postAlert(router, tc.path, tc.auth, tc.body)
		if rec.Code != tc.want {
			t.Errorf("%s：状态码 %d，期望 %d（%s）", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}

	// 两次正常推送是同一条告警：只建 1 条故障。
	req := httptest.NewRequest(http.MethodGet, "/api/v1/incidents?project_id=demo&environment=dev&status=open", nil)
	req.Header.Set("Authorization", "Bearer web-token")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	var list struct {
		Incidents []incident.Incident `json:"incidents"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("%v：%s", err, rec.Body.String())
	}
	if len(list.Incidents) != 1 || list.Incidents[0].FiredCount != 2 || list.Incidents[0].AlertName != "DemoHostCPUHigh" {
		t.Errorf("故障列表不对：%+v", list.Incidents)
	}
}

func basic(user, password string) string {
	req, _ := http.NewRequest(http.MethodGet, "/", nil)
	req.SetBasicAuth(user, password)
	return strings.TrimPrefix(req.Header.Get("Authorization"), "Basic ")
}

// 告警归并：同一台机器的两条告警归到一条故障；只读账号不能拆分合并；拆分、合并都记操作日志。
func TestSplitMergeEndpoints(t *testing.T) {
	t.Setenv("TEST_WEBHOOK_TOKEN", "hook-secret")
	inv, err := inventory.Parse([]byte(webhookInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	svc := access.NewService(db, "install-secret")
	if _, err := svc.EnsureRoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	incidents := incident.NewService(db, inv, nil, nil, incident.Config{})
	router := NewRouter(&Handlers{Inventory: inv, Incidents: incidents, Access: svc})
	_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"SimpleOps"}`)
	admin := out["token"].(string)
	callAs(t, router, admin, http.MethodPost, "/api/v1/users", `{"username":"zhaoliu","role":"viewer","password":"Init-pass1"}`)
	_, out = call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"zhaoliu","password":"Init-pass1"}`)
	viewer := out["token"].(string)
	callAs(t, router, viewer, http.MethodPut, "/api/v1/me/password", `{"old_password":"Init-pass1","new_password":"Zhaoliu-pass-2"}`)

	port := `{"version":"4","groupKey":"g2","alerts":[{"status":"firing",
	  "labels":{"alertname":"DemoAppPortDown","instance":"http://localhost:30080/healthz","severity":"critical"},
	  "annotations":{"summary":"storefront 端口无法访问"},"startsAt":"2026-12-08T01:00:30Z","fingerprint":"def"}]}`
	if rec := postAlert(router, "/api/v1/alerts/demo/dev/am", "Bearer hook-secret", webhookBody); rec.Code != http.StatusAccepted {
		t.Fatal(rec.Body.String())
	}
	rec := postAlert(router, "/api/v1/alerts/demo/dev/am", "Bearer hook-secret", port)
	if !strings.Contains(rec.Body.String(), `"merged":[1]`) {
		t.Fatalf("同一机器的告警应归并到 #1：%s", rec.Body.String())
	}

	code, detail := callAs(t, router, viewer, http.MethodGet, "/api/v1/incidents/1", "")
	alerts, _ := detail["alerts"].([]any)
	if code != http.StatusOK || len(alerts) != 2 || detail["alert_count"].(float64) != 2 || detail["severity"] != "critical" {
		t.Fatalf("详情应有 2 条关联告警、级别严重：%d %v", code, detail)
	}
	portID := alerts[0].(map[string]any)["id"].(float64) // 最严重的在前
	body := `{"alert_id":` + strconv.Itoa(int(portID)) + `}`
	if code, _ := callAs(t, router, viewer, http.MethodPost, "/api/v1/incidents/1/split", body); code != http.StatusForbidden {
		t.Errorf("只读账号不能拆分：%d", code)
	}
	code, out = callAs(t, router, admin, http.MethodPost, "/api/v1/incidents/1/split", body)
	if code != http.StatusOK || out["created"].(map[string]any)["alert_name"] != "DemoAppPortDown" {
		t.Fatalf("拆分失败：%d %v", code, out)
	}
	newID := int(out["created"].(map[string]any)["id"].(float64))
	if code, _ := callAs(t, router, viewer, http.MethodPost, "/api/v1/incidents/merge", `{"target_id":1,"incident_ids":[`+strconv.Itoa(newID)+`]}`); code != http.StatusForbidden {
		t.Errorf("只读账号不能合并：%d", code)
	}
	if code, out := callAs(t, router, admin, http.MethodPost, "/api/v1/incidents/merge", `{"target_id":1,"incident_ids":[1]}`); code != http.StatusBadRequest {
		t.Errorf("只选一条应返回 400：%d %v", code, out)
	}
	code, out = callAs(t, router, admin, http.MethodPost, "/api/v1/incidents/merge", `{"target_id":1,"incident_ids":[`+strconv.Itoa(newID)+`]}`)
	if code != http.StatusOK || out["alert_count"].(float64) != 2 {
		t.Fatalf("合并失败：%d %v", code, out)
	}

	_, logs := callAs(t, router, admin, http.MethodGet, "/api/v1/audit-logs?limit=50", "")
	raw, _ := json.Marshal(logs)
	if !strings.Contains(string(raw), "把故障 #1 的告警 DemoAppPortDown 拆成新故障 #2") || !strings.Contains(string(raw), "把故障 #2 合并到 #1") {
		t.Errorf("操作日志应记拆分和合并：%s", raw)
	}

	// 告警接入里带归并规则（默认值）
	_, sources := callAs(t, router, viewer, http.MethodGet, "/api/v1/alert-sources?project_id=demo&environment=dev", "")
	src := sources["sources"].([]any)[0].(map[string]any)["grouping"].(map[string]any)
	if src["enabled"] != true || src["window_minutes"].(float64) != 10 || src["wait_seconds"].(float64) != 60 {
		t.Errorf("归并规则默认值不对：%v", src)
	}
}
