package httpapi

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/skill"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
	"github.com/zed123-hub/simpleops-agent/internal/task"
)

// 在页面上删环境：它启用中的任务一起暂停，返回暂停了几个；别的环境的任务不动。
func TestDeleteEnvironmentPausesTasks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.json")
	if err := os.WriteFile(path, []byte(onboardingInventory), 0o600); err != nil {
		t.Fatal(err)
	}
	inv, err := inventory.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	svc := access.NewService(db, "install-secret")
	if _, err := svc.EnsureRoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	tasks := task.NewService(db, inv, nil, nil, skill.NewService(db), task.Config{Queue: jobs.NewPGQueue(db)})
	router := NewRouter(&Handlers{Inventory: inv, Editor: inventory.NewEditor(inv, path, nil), Access: svc, Tasks: tasks})
	_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"SimpleOps"}`)
	admin := out["token"].(string)

	change := func(body string) map[string]any {
		code, out := callAs(t, router, admin, http.MethodPost, "/api/v1/inventory/changes", body)
		if code != http.StatusOK {
			t.Fatalf("修改资源登记：%d %v", code, out)
		}
		return out
	}
	out = change(`{"op":"add","kind":"environment","project_id":"default","item":{"id":"old","name":"旧环境","timezone":"Asia/Tokyo"}}`)
	if out["paused_tasks"].(float64) != 0 {
		t.Fatalf("加环境不该暂停任务：%v", out)
	}
	for _, env := range []string{"old", "default"} {
		// 一次性任务建好就是启用的
		code, out := callAs(t, router, admin, http.MethodPost, "/api/v1/tasks", `{"project_id":"default","environment":"`+env+`","name":"查证书",
			"instructions":"检查证书","trigger_kind":"once","run_at":"`+time.Now().Add(24*time.Hour).Format(time.RFC3339)+`"}`)
		if code != http.StatusCreated {
			t.Fatalf("建任务：%d %v", code, out)
		}
	}
	out = change(`{"op":"delete","kind":"environment","project_id":"default","id":"old"}`)
	if out["paused_tasks"].(float64) != 1 {
		t.Fatalf("删环境应暂停它的 1 个任务：%v", out)
	}
	for id, want := range map[uint]string{1: task.StatusPaused, 2: task.StatusEnabled} {
		if got, err := tasks.Get(context.Background(), id); err != nil || got.Status != want {
			t.Errorf("任务 #%d 应为 %s：%v %+v", id, want, err, got)
		}
	}
}
