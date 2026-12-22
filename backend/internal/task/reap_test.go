package task

import (
	"context"
	"testing"
	"time"
)

// 程序被强行杀掉后，还写着“运行中”的运行要收尾：记成失败、发通知，之后能再运行、能删除。
// 时长上限再长也一样（以前上限设成 26 分钟以上就永远卡住）。正在跑的、刚开始的不动。
func TestInterruptedRunIsClosed(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	in := dailyInput()
	in.TimeoutMinutes, in.NotifyMode = 60, NotifyAbnormal
	task, _, err := env.svc.Create(ctx, env.scope, in, "owner")
	if err != nil {
		t.Fatal(err)
	}
	add := func(conversation uint, started time.Duration) *Run {
		run := env.svc.newRun(task, RunSchedule, "定时", "调度", nil)
		at := time.Now().Add(-started)
		run.Status, run.StartedAt, run.ConversationID = RunRunning, &at, &conversation
		if err := env.svc.db.Create(run).Error; err != nil {
			t.Fatal(err)
		}
		return run
	}
	dead := add(501, 5*time.Minute)
	alive := add(502, 40*time.Minute)
	fresh := add(503, 5*time.Second)
	env.asker.answering = 502

	if err := env.svc.reapRuns(ctx); err != nil {
		t.Fatal(err)
	}
	status := func(run *Run) *Run {
		got, err := env.svc.GetRun(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := status(dead); got.Status != RunFailed || got.Error != "服务重启，这次运行中断了" || got.FinishedAt == nil {
		t.Fatalf("中断的要收尾：%+v", got)
	}
	if status(alive).Status != RunRunning || status(fresh).Status != RunRunning {
		t.Fatal("还在跑的、刚开始的不能动")
	}
	if n := len(env.notifier.messages()); n != 1 {
		t.Fatalf("中断要按任务的通知方式通知一次：%d", n)
	}
	if err := env.svc.reapRuns(ctx); err != nil || len(env.notifier.messages()) != 1 {
		t.Fatalf("不能重复收尾：%v", err)
	}
	// 全部收尾以后又能运行、能删除
	env.svc.db.Model(&Run{}).Where("id IN ?", []uint{alive.ID, fresh.ID}).Update("status", RunDone)
	if _, err := env.svc.Delete(ctx, task.ID); err != nil {
		t.Fatalf("收尾后应能删除：%v", err)
	}
}
