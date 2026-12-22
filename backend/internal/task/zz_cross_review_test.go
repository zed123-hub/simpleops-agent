package task

// 独立交叉审查（rc.18 的 21 条修复）写的反例测试：修好之前全部失败。后面三条是按同样的现象补的。

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
)

// midAsker 在回答到一半时执行 during。
type midAsker struct {
	*fakeAsker
	during func()
}

func (m *midAsker) AskWithLimits(ctx context.Context, id uint, q string, sink event.Sink, l agent.Limits) (*chat.Message, error) {
	m.during()
	return m.fakeAsker.AskWithLimits(ctx, id, q, sink, l)
}

// K1：一次性任务正在跑的时候改成新的时间，保存成功；跑完以后新时间被清掉，永远不会再跑。
func TestCrossReviewK1RescheduleOnceWhileRunning(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	in := Input{Name: "明早检查", Instructions: "检查证书", TriggerKind: TriggerOnce, RunAt: ptr(time.Now().Add(time.Hour))}
	once, _, err := env.svc.Create(ctx, env.scope, in, "owner")
	if err != nil {
		t.Fatal(err)
	}
	next := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Minute)
	env.svc.asker = &midAsker{fakeAsker: env.asker, during: func() {
		in.RunAt = &next
		got, err := env.svc.Update(ctx, once.ID, in, "owner")
		if err != nil || got.NextRunAt == nil || !got.NextRunAt.Equal(next) {
			t.Errorf("测试前提：运行中改时间应能保存：%v %+v", err, got)
		}
	}}
	cur, _ := env.svc.Get(ctx, once.ID)
	run := env.svc.newRun(cur, RunSchedule, "定时", "调度", nil)
	if err := env.svc.db.Create(run).Error; err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(runPayload{RunID: run.ID})
	if err := env.svc.handleRun(ctx, &jobs.Job{Payload: payload}); err != nil {
		t.Fatal(err)
	}
	got, _ := env.svc.Get(ctx, once.ID)
	t.Logf("跑完以后：状态 %s，下次运行 %v，run_at %v", got.Status, got.NextRunAt, got.RunAt)
	if got.Status != StatusEnabled || got.NextRunAt == nil {
		t.Error("运行中改的新时间在跑完时被清掉了，任务不会再跑")
	}
}

// K2：运行记录已经建好、还没放进队列时程序被杀：记录一直是“排队中”，任务再也不跑、也不能手动跑。
func TestCrossReviewK2OrphanQueuedRun(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	task, _, err := env.svc.Create(ctx, env.scope, dailyInput(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Minute)
	env.svc.db.Model(&Task{}).Where("id = ?", task.ID).Updates(map[string]any{"status": StatusEnabled, "next_run_at": past})
	cur, _ := env.svc.Get(ctx, task.ID)
	orphan := env.svc.newRun(cur, RunSchedule, "定时", "调度", nil)
	orphan.CreatedAt = time.Now().Add(-48 * time.Hour)
	if err := env.svc.db.Create(orphan).Error; err != nil {
		t.Fatal(err)
	}
	var queued int64
	env.svc.db.Table("jobs").Count(&queued)
	_, _ = env.svc.dispatchDue(ctx)
	if err := env.svc.reapRuns(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := env.svc.GetRun(ctx, orphan.ID)
	_, runErr := env.svc.RunNow(ctx, task.ID, "owner")
	t.Logf("队列里有 %d 个后台任务；两天前的运行 #%d 现在是 %s；手动运行：%v", queued, orphan.ID, got.Status, runErr)
	if got.Status != RunFailed || got.Error != "服务重启，这次运行没有开始" || runErr != nil {
		t.Errorf("两天前就排队、队列里没有对应的后台任务，应收尾、能再运行：%s %q %v", got.Status, got.Error, runErr)
	}
}

// K3：收尾时有一条读不出来（会话的回答状态查不到），后面几条都不收尾。
type brokenAnswering struct {
	*fakeAsker
	bad uint
}

func (b *brokenAnswering) Answering(ctx context.Context, id uint, d time.Duration) (bool, error) {
	if id == b.bad {
		return false, context.DeadlineExceeded
	}
	return b.fakeAsker.Answering(ctx, id, d)
}

func TestCrossReviewK3ReapContinuesAfterError(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	env.svc.asker = &brokenAnswering{fakeAsker: env.asker, bad: 901}
	var ids []uint
	for i, conv := range []uint{901, 902} {
		in := dailyInput()
		in.Name = []string{"甲", "乙"}[i]
		task, _, err := env.svc.Create(ctx, env.scope, in, "owner")
		if err != nil {
			t.Fatal(err)
		}
		run := env.svc.newRun(task, RunSchedule, "定时", "调度", nil)
		started := time.Now().Add(-time.Hour)
		run.Status, run.StartedAt, run.ConversationID = RunRunning, &started, ptr(conv)
		if err := env.svc.db.Create(run).Error; err != nil {
			t.Fatal(err)
		}
		ids = append(ids, run.ID)
	}
	err := env.svc.reapRuns(ctx)
	second, _ := env.svc.GetRun(ctx, ids[1])
	t.Logf("reapRuns 返回 %v；第二条 %s", err, second.Status)
	if second.Status == RunRunning {
		t.Error("第一条查不到状态，后面中断的运行也不收尾了")
	}
}

// K1 的另外两种时机：排在队里还没轮到时改时间；新时间到了、上次还没跑完（等它跑完再跑，不能丢）。
func TestRescheduleOnceWhileQueued(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	in := Input{Name: "明早检查", Instructions: "检查证书", TriggerKind: TriggerOnce, RunAt: ptr(time.Now().Add(2 * time.Minute))}
	once, _, err := env.svc.Create(ctx, env.scope, in, "owner")
	if err != nil {
		t.Fatal(err)
	}
	at := func(d time.Duration) { env.svc.now = func() time.Time { return time.Now().Add(d) } }
	last := func() *Run {
		got, _ := env.svc.Get(ctx, once.ID)
		run, err := env.svc.GetRun(ctx, *got.LastRunID)
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	handle := func(run *Run) *Task {
		payload, _ := json.Marshal(runPayload{RunID: run.ID})
		if err := env.svc.handleRun(ctx, &jobs.Job{Payload: payload}); err != nil {
			t.Fatal(err)
		}
		got, _ := env.svc.Get(ctx, once.ID)
		return got
	}

	at(3 * time.Minute)
	if n, _ := env.svc.dispatchDue(ctx); n != 1 {
		t.Fatal("到点应排上")
	}
	first := last()
	in.RunAt = ptr(time.Now().Add(5 * time.Minute))
	if _, err := env.svc.Update(ctx, once.ID, in, "owner"); err != nil {
		t.Fatal(err)
	}
	at(6 * time.Minute)
	if n, _ := env.svc.dispatchDue(ctx); n != 0 {
		t.Fatal("上次还没跑完，先不排")
	}
	if got := handle(first); got.Status != StatusEnabled || got.NextRunAt == nil {
		t.Fatalf("新时间不能丢：%s %v", got.Status, got.NextRunAt)
	}
	if n, _ := env.svc.dispatchDue(ctx); n != 1 || last().ID == first.ID {
		t.Fatal("上次跑完了，应按新时间再跑一次")
	}
	if got := handle(last()); got.Status != StatusDone || got.NextRunAt != nil {
		t.Fatalf("跑完就是已完成：%s %v", got.Status, got.NextRunAt)
	}
}

// 还没到点就手动提前跑的：跑完算已完成，不再按原定时间跑；这次中断了也一样，收尾后不会卡在“已启用”。
func TestRunOnceEarlyThenDone(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	for _, interrupted := range []bool{false, true} {
		once, _, err := env.svc.Create(ctx, env.scope, Input{Name: fmt.Sprint("检查", interrupted), Instructions: "检查证书", TriggerKind: TriggerOnce,
			RunAt: ptr(time.Now().Add(time.Hour))}, "owner")
		if err != nil {
			t.Fatal(err)
		}
		run, err := env.svc.RunNow(ctx, once.ID, "owner")
		if err != nil {
			t.Fatal(err)
		}
		if interrupted {
			env.svc.db.Model(run).Updates(map[string]any{"status": RunRunning, "started_at": time.Now().Add(-time.Hour), "conversation_id": 901})
			err = env.svc.reapRuns(ctx)
		} else {
			payload, _ := json.Marshal(runPayload{RunID: run.ID})
			err = env.svc.handleRun(ctx, &jobs.Job{Payload: payload})
		}
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := env.svc.Get(ctx, once.ID); got.Status != StatusDone || got.NextRunAt != nil {
			t.Errorf("中断=%v：应为已完成、不再安排：%s %v", interrupted, got.Status, got.NextRunAt)
		}
	}
}

// K2 不能误伤：排在队里等了很久的（前面的任务跑得久）、刚建好记录还没排进去的，都不动。
func TestQueuedRunInQueueIsKept(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	in := dailyInput()
	waiting, _, err := env.svc.Create(ctx, env.scope, in, "owner")
	if err != nil {
		t.Fatal(err)
	}
	run, err := env.svc.Trial(ctx, waiting.ID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	env.svc.db.Model(run).UpdateColumn("created_at", time.Now().Add(-3*time.Hour))
	in.Name = "刚建好"
	fresh, _, err := env.svc.Create(ctx, env.scope, in, "owner")
	if err != nil {
		t.Fatal(err)
	}
	justNow := env.svc.newRun(fresh, RunSchedule, "定时", "调度", nil)
	if err := env.svc.db.Create(justNow).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.svc.reapRuns(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uint{run.ID, justNow.ID} {
		if got, _ := env.svc.GetRun(ctx, id); got.Status != RunQueued {
			t.Errorf("运行 #%d 还会跑，不该收尾：%s", id, got.Status)
		}
	}
}
