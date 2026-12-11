package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/skill"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
	"github.com/zed123-hub/simpleops-agent/internal/task"
)

// 任务（docs/design/23）：只读账号能看不能建；运维能建、试跑；没试跑不能启用；每步记操作日志；预览列出下 3 次。
func TestTaskEndpoints(t *testing.T) {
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
	router := NewRouter(&Handlers{Inventory: inv, Access: svc, Tasks: tasks})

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

	body := `{"project_id":"demo","environment":"dev","name":"每日磁盘巡检","instructions":"检查磁盘使用率，超过 80% 算异常",
		"trigger_kind":"schedule","schedule":{"every":"week","time":"08:30","weekdays":[1,2,3,4,5]}}`
	if code, _ := callAs(t, router, viewer, http.MethodPost, "/api/v1/tasks", body); code != http.StatusForbidden {
		t.Fatalf("只读账号不能建任务：%d", code)
	}
	code, out := callAs(t, router, op, http.MethodPost, "/api/v1/tasks", body)
	if code != http.StatusCreated {
		t.Fatalf("运维建任务：%d %v", code, out)
	}
	created := out["task"].(map[string]any)
	if created["status"] != "trial" || created["max_iterations"].(float64) != 12 {
		t.Fatalf("新建的定时任务应待试跑、上限取默认：%v", created)
	}
	if code, out := callAs(t, router, op, http.MethodPost, "/api/v1/tasks", `{"project_id":"demo","environment":"dev","name":"x",
		"instructions":"y","trigger_kind":"schedule","schedule":{"every":"day","time":"9点"}}`); code != http.StatusBadRequest {
		t.Fatalf("时间不合法应 400：%d %v", code, out)
	}
	if code, _ := callAs(t, router, op, http.MethodPost, "/api/v1/tasks/1/enable", ""); code != http.StatusConflict && code != http.StatusBadRequest {
		t.Fatalf("没试跑不能启用：%d", code)
	}
	if code, _ := callAs(t, router, viewer, http.MethodPost, "/api/v1/tasks/1/trial", ""); code != http.StatusForbidden {
		t.Fatalf("只读账号不能试跑：%d", code)
	}
	code, out = callAs(t, router, op, http.MethodPost, "/api/v1/tasks/1/trial", "")
	if code != http.StatusOK || out["run"].(map[string]any)["trigger"] != "trial" {
		t.Fatalf("试跑应排上队：%d %v", code, out)
	}
	if code, out := callAs(t, router, op, http.MethodPost, "/api/v1/tasks/1/trial", ""); code != http.StatusConflict {
		t.Fatalf("上一次还没跑完不能再试跑：%d %v", code, out)
	}

	code, out = callAs(t, router, viewer, http.MethodGet, "/api/v1/tasks?project_id=demo&environment=dev", "")
	// 列表里第一行是这个环境的内置任务“新故障自动调查”（第一次看列表时建好）
	if code != http.StatusOK || len(out["tasks"].([]any)) != 2 || out["defaults"].(map[string]any)["daily_limit"].(float64) != 20 ||
		out["tasks"].([]any)[0].(map[string]any)["builtin"] != "investigation" {
		t.Fatalf("只读账号能看任务列表：%d %v", code, out)
	}
	code, out = callAs(t, router, viewer, http.MethodGet, "/api/v1/tasks/1", "")
	if code != http.StatusOK || len(out["runs"].([]any)) != 1 {
		t.Fatalf("任务详情带运行记录：%d %v", code, out)
	}
	if code, _ := callAs(t, router, viewer, http.MethodGet, "/api/v1/tasks/1/runs/99", ""); code != http.StatusNotFound {
		t.Fatalf("不存在的运行应 404：%d", code)
	}
	code, out = callAs(t, router, viewer, http.MethodPost, "/api/v1/tasks/schedule-preview",
		`{"project_id":"demo","environment":"dev","schedule":{"every":"month_workday","time":"09:00","day":1}}`)
	if code != http.StatusOK || out["text"] != "每月第 1 个工作日 09:00" || len(out["next"].([]any)) != 3 {
		t.Fatalf("预览应说明规则并列出下 3 次：%d %v", code, out)
	}

	var actions []string
	db.Model(&access.Entry{}).Where("action LIKE 'task.%'").Order("id").Pluck("action", &actions)
	if len(actions) != 2 || actions[0] != "task.create" || actions[1] != "task.trial" {
		t.Errorf("建任务和试跑应记操作日志：%v", actions)
	}
	if code, _ := callAs(t, router, viewer, http.MethodDelete, "/api/v1/tasks/1", ""); code != http.StatusForbidden {
		t.Fatalf("只读账号不能删任务：%d", code)
	}
	if code, _ := callAs(t, router, op, http.MethodDelete, "/api/v1/tasks/1", ""); code != http.StatusConflict {
		t.Fatalf("还有运行在排队时不能删：%d", code)
	}
}
