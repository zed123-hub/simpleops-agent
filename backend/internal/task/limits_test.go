package task

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
)

// 每小时一次的任务一天要跑 24 次：没填每天上限时默认要够用（以前默认 20 次，每天最后 4 次不跑）。
// 人自己填了更小的数照他填的来。
func TestHourlyTaskDefaultDailyLimit(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	create := func(s Schedule, limit int) int {
		in := dailyInput()
		in.Schedule, in.DailyLimit = &s, limit
		task, _, err := env.svc.Create(ctx, env.scope, in, "owner")
		if err != nil {
			t.Fatal(err)
		}
		return task.DailyLimit
	}
	if got := create(Schedule{Every: EveryHours, Time: "00:05", Hours: 1}, 0); got != 24 {
		t.Errorf("每小时一次默认应为 24 次，得到 %d", got)
	}
	if got := create(Schedule{Every: EveryDay, Time: "09:00"}, 0); got != defaultDailyLimit {
		t.Errorf("每天一次的默认不变，得到 %d", got)
	}
	if got := create(Schedule{Every: EveryHours, Time: "00:05", Hours: 1}, 10); got != 10 {
		t.Errorf("自己填的数不改，得到 %d", got)
	}
}

// 一次性任务跑完以后改成新的时间，要重新安排（以前保存成功、但永远不会再跑）。只改别的内容不重跑。
func TestRescheduleFinishedOnceTask(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	in := Input{Name: "明早检查", Instructions: "检查证书", TriggerKind: TriggerOnce, RunAt: ptr(time.Now().Add(time.Hour))}
	once, _, err := env.svc.Create(ctx, env.scope, in, "owner")
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Minute)
	env.svc.db.Model(&Task{}).Where("id = ?", once.ID).Updates(map[string]any{"status": StatusDone, "run_at": past, "next_run_at": nil})

	in.RunAt, in.Name = &past, "改个名字"
	got, err := env.svc.Update(ctx, once.ID, in, "owner")
	if err != nil || got.Status != StatusDone || got.NextRunAt != nil || got.Name != "改个名字" {
		t.Fatalf("只改名字应能保存、不重跑：%v %+v", err, got)
	}
	in.RunAt = ptr(time.Now().Add(3 * time.Hour).UTC().Truncate(time.Minute))
	got, err = env.svc.Update(ctx, once.ID, in, "owner")
	if err != nil || got.Status != StatusEnabled || got.NextRunAt == nil || !got.NextRunAt.Equal(*in.RunAt) {
		t.Fatalf("改了时间应重新安排：%v %+v", err, got)
	}
	in.RunAt = ptr(time.Now().Add(-time.Hour))
	if _, err := env.svc.Update(ctx, once.ID, in, "owner"); err == nil {
		t.Fatal("改成过去的时间要拒绝")
	}
}

// 环境删掉以后，它的任务要停下来：不再到点运行，也不能启用、运行；内置的自动调查不动，环境加回来照常。
func TestRemovedEnvironmentStopsTasks(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "inventory.json")
	if err := os.WriteFile(path, []byte(testInventory), 0o600); err != nil {
		t.Fatal(err)
	}
	editor := inventory.NewEditor(env.svc.inventory, path, nil)
	apply := func(c inventory.Change) {
		if _, err := editor.Apply(c); err != nil {
			t.Fatal(err)
		}
	}
	apply(inventory.Change{Op: "add", Kind: "environment", ProjectID: "demo", Item: json.RawMessage(`{"id":"old","name":"旧环境","timezone":"Asia/Tokyo"}`)})
	old := inventory.Scope{ProjectID: "demo", Environment: "old"}
	add := func(scope inventory.Scope) *Task {
		task, _, err := env.svc.Create(ctx, scope, dailyInput(), "owner")
		if err != nil {
			t.Fatal(err)
		}
		env.svc.db.Model(&Task{}).Where("id = ?", task.ID).Updates(map[string]any{"status": StatusEnabled, "next_run_at": time.Now().Add(-time.Minute)})
		return task
	}
	gone, late, kept := add(old), add(old), add(env.scope)
	builtin, err := env.svc.ensureBuiltin(ctx, old)
	if err != nil {
		t.Fatal(err)
	}
	apply(inventory.Change{Op: "delete", Kind: "environment", ProjectID: "demo", ID: "old"})

	// 登记文件是直接改的、没经过页面：到点那次不跑，并把任务停下来
	run := env.svc.newRun(late, RunSchedule, "定时", "调度", nil)
	if err := env.svc.db.Create(run).Error; err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(runPayload{RunID: run.ID})
	if err := env.svc.handleRun(ctx, &jobs.Job{Payload: payload}); err != nil {
		t.Fatal(err)
	}
	if got, _ := env.svc.GetRun(ctx, run.ID); got.Status != RunSkipped || got.Error != environmentGoneText {
		t.Fatalf("环境没了不应运行：%+v", got)
	}
	if n, err := env.svc.PauseRemoved(ctx, old, "owner"); err != nil || n != 0 {
		t.Fatalf("上一步应已全部停下：%d %v", n, err)
	}
	for _, x := range []struct {
		id   uint
		want string
	}{{gone.ID, StatusPaused}, {late.ID, StatusPaused}, {kept.ID, StatusEnabled}, {builtin.ID, StatusEnabled}} {
		if got, _ := env.svc.Get(ctx, x.id); got.Status != x.want || (x.want == StatusPaused && got.NextRunAt != nil) {
			t.Errorf("任务 #%d 应为 %s：%s %v", x.id, x.want, got.Status, got.NextRunAt)
		}
	}
	if _, err := env.svc.Enable(ctx, gone.ID, "owner"); err == nil {
		t.Error("环境没了不能启用")
	}
	if _, err := env.svc.RunNow(ctx, gone.ID, "owner"); err == nil {
		t.Error("环境没了不能运行")
	}
}
