package task

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/jobs"
)

// brokenQueue 排队总是失败。
type brokenQueue struct{ jobs.Queue }

func (brokenQueue) Enqueue(context.Context, string, any, ...jobs.Option) error {
	return errors.New("数据库暂时连不上")
}

// 还没到点的一次性任务，手动提前跑、排队失败：页面报错，这次没跑成，原来定的时间不该丢。
func TestRound2RunNowEnqueueFailureKeepsSchedule(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	once, _, err := env.svc.Create(ctx, env.scope, Input{Name: "明早检查", Instructions: "检查证书", TriggerKind: TriggerOnce,
		RunAt: ptr(time.Now().Add(time.Hour))}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	env.svc.cfg.Queue = brokenQueue{env.svc.cfg.Queue}
	if _, err := env.svc.RunNow(ctx, once.ID, "owner"); err == nil {
		t.Fatal("测试前提：应排队失败")
	}
	got, _ := env.svc.Get(ctx, once.ID)
	if got.Status == StatusEnabled && got.NextRunAt == nil {
		t.Errorf("手动运行没排上，原来定的时间也没了：状态 %s，下次运行 %v，任务再也不会跑", got.Status, got.NextRunAt)
	}
}

// 到点自动运行时排队失败也一样：时间留着，下次调度再排，跑完才算已完成。
func TestDispatchEnqueueFailureRetries(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	once, _, err := env.svc.Create(ctx, env.scope, Input{Name: "检查", Instructions: "检查证书", TriggerKind: TriggerOnce,
		RunAt: ptr(time.Now().Add(2 * time.Minute))}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	env.svc.now = func() time.Time { return time.Now().Add(3 * time.Minute) }
	queue := env.svc.cfg.Queue
	env.svc.cfg.Queue = brokenQueue{queue}
	if _, err := env.svc.dispatchDue(ctx); err != nil {
		t.Fatal(err)
	}
	failed, _ := env.svc.Get(ctx, once.ID)
	if run, _ := env.svc.GetRun(ctx, *failed.LastRunID); run.Status != RunFailed || failed.NextRunAt == nil {
		t.Fatalf("没排上的那次记成出错、时间留着：%s %v", run.Status, failed.NextRunAt)
	}
	env.svc.cfg.Queue = queue
	if n, _ := env.svc.dispatchDue(ctx); n != 1 {
		t.Fatal("队列恢复以后，下次调度应再排一次")
	}
	if got, _ := env.svc.Get(ctx, once.ID); *got.LastRunID == *failed.LastRunID || got.NextRunAt != nil {
		t.Fatalf("排上了新的一次，时间清空：%v", got.NextRunAt)
	}
}
