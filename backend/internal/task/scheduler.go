package task

import (
	"context"
	"fmt"
	"log"
	"time"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/background"
)

// 本文件是调度：每隔一会儿（默认 30 秒）看一次有没有到点的任务，到点的建一条运行记录、排进队列，
// 再算出下一次的时间。服务停机错过的定时任务，开机后只补跑最近一次（标“补跑”），不会一口气补好几次。

// catchupAfter：到点后超过这么久才轮到，就算“补跑”（服务那时没在运行）。
const catchupAfter = 10 * time.Minute

// Start 启动任务处理器（定时 / 一次性、事件各一个）和调度器，直到 ctx 被取消。
func (s *Service) Start(ctx context.Context) {
	if s.worker == nil {
		return
	}
	s.worker.Start(ctx)
	s.eventWorker.Start(ctx)
	background.Go(ctx, "任务调度", func() {
		s.tick(ctx) // 开机先看一次：停机期间错过的任务马上补跑
		ticker := time.NewTicker(s.cfg.Tick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.tick(ctx)
			}
		}
	})
}

// tick 处理一次到点的任务。
func (s *Service) tick(ctx context.Context) {
	if _, err := s.dispatchDue(ctx); err != nil && ctx.Err() == nil {
		log.Printf("任务调度出错：%v", err)
	}
}

// dispatchDue 把到点的任务排进队列，返回排了几个运行（测试直接调用）。
func (s *Service) dispatchDue(ctx context.Context) (int, error) {
	now := s.now()
	var queued []struct {
		task *Task
		run  *Run
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		due, err := lockDue(tx, now)
		if err != nil {
			return err
		}
		for i := range due {
			t := &due[i]
			run, next := s.planDue(tx, t, now)
			if err := tx.Model(&Task{}).Where("id = ?", t.ID).Update("next_run_at", next).Error; err != nil {
				return err
			}
			if run == nil {
				continue
			}
			if err := tx.Create(run).Error; err != nil {
				return err
			}
			if run.Status == RunQueued {
				queued = append(queued, struct {
					task *Task
					run  *Run
				}{t, run})
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for _, q := range queued {
		if err := s.enqueueAfter(ctx, q.task, q.run, 0); err != nil {
			log.Printf("任务 #%d：%v", q.task.ID, err)
		}
	}
	return len(queued), nil
}

// planDue 决定一个到点的任务这次怎么跑，返回要建的运行记录（可能是“没执行”的记录，或者 nil）和下次运行时间。
func (s *Service) planDue(tx *gorm.DB, t *Task, now time.Time) (*Run, *time.Time) {
	loc := s.location(t.ProjectID, t.Environment)
	due := *t.NextRunAt
	var next *time.Time
	trigger, detail := RunOnce, "一次性任务，指定时间 "+due.In(loc).Format("01-02 15:04")
	if t.TriggerKind == TriggerSchedule {
		n := t.Schedule.Next(now, loc)
		next = &n
		trigger, detail = RunSchedule, "定时 "+due.In(loc).Format("01-02 15:04")+"（"+t.Schedule.Describe()+"）"
		if now.Sub(due) > catchupAfter {
			trigger = RunCatchup
			detail = fmt.Sprintf("补跑：本该 %s 运行，那时服务没在运行（只补跑最近一次）", due.In(loc).Format("01-02 15:04"))
		}
	}
	// 同一个任务上一次还没跑完：这次不跑，记一笔（定时任务等下一次，一次性任务等它跑完）。
	var busy int64
	tx.Model(&Run{}).Where("task_id = ? AND status IN ?", t.ID, []string{RunQueued, RunRunning}).Count(&busy)
	if busy > 0 {
		if t.TriggerKind == TriggerOnce {
			return nil, nil
		}
		run := s.newRun(t, trigger, detail, "调度", &due)
		run.Status, run.Error, run.FinishedAt = RunSkipped, "上一次运行还没结束，这次跳过", &now
		return run, next
	}
	// 每天自动运行的次数上限（按环境时区的自然日），防止规则写错把 token 烧光。
	local := now.In(loc)
	dayStart := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	var today int64
	tx.Model(&Run{}).Where("task_id = ? AND created_at >= ? AND trigger IN ? AND status <> ?", t.ID, dayStart,
		[]string{RunSchedule, RunCatchup, RunOnce, RunEvent}, RunSkipped).Count(&today)
	if int(today) >= t.DailyLimit {
		run := s.newRun(t, trigger, detail, "调度", &due)
		run.Status, run.FinishedAt = RunSkipped, &now
		run.Error = fmt.Sprintf("今天已经自动运行了 %d 次，到达每天最多 %d 次的上限，这次没执行", today, t.DailyLimit)
		return run, next
	}
	return s.newRun(t, trigger, detail, "调度", &due), next
}
