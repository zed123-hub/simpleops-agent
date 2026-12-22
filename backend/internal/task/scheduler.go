package task

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/background"
)

// 本文件是调度：每隔一会儿（默认 30 秒）看一次有没有到点的任务，到点的建一条运行记录、排进队列，
// 再算出下一次的时间。服务停机错过的定时任务，开机后只补跑最近一次（标“补跑”），不会一口气补好几次。
// 同时检查有没有跑到一半就中断的运行（程序被强行杀掉、断电），有就收尾。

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

// tick 处理一次到点的任务，并收尾中断了的运行。
func (s *Service) tick(ctx context.Context) {
	if err := s.reapRuns(ctx); err != nil && ctx.Err() == nil {
		log.Printf("任务：检查中断的运行出错：%v", err)
	}
	if _, err := s.dispatchDue(ctx); err != nil && ctx.Err() == nil {
		log.Printf("任务调度出错：%v", err)
	}
}

// reapGrace：开始运行、答完之后这么久以内不算中断（会话还没建好，或者结果正在保存）。
const reapGrace = time.Minute

// builtinGrace：故障调查超过时长上限这么久还没结束，才算中断（到了上限以后还要写阶段性答复、保存结果）。
// 留得宽一些：本地模型不限时长，可能跑得很久；内置任务的“运行中”也不挡别的事。
const builtinGrace = 2 * time.Hour

// reapRuns 把中断了的运行记成失败：
//   - 还写着“运行中”，但它的会话早就没在回答了；
//   - 还写着“排队中”，但后台队列里没有它（建好记录、还没排进队列时服务断了）。
//
// 程序被强行杀掉（断电、内存不足）时运行记录来不及改，不收尾的话任务会一直被它占着，之后不能再运行，也不能删除。
// 看会话有没有在回答、队列里有没有，而不是看是不是刚启动：别的服务实例正在跑的不能误伤。
// 一条查不清楚的不影响别的：记进日志，接着看下一条，下次再查。
func (s *Service) reapRuns(ctx context.Context) error {
	var runs []Run
	before := s.now().Add(-reapGrace)
	if err := s.db.WithContext(ctx).Where("(status = ? AND started_at < ?) OR (status = ? AND created_at < ?)",
		RunRunning, before, RunQueued, before).Order("id").Find(&runs).Error; err != nil {
		return err
	}
	for i := range runs {
		if err := s.reapRun(ctx, &runs[i]); err != nil && ctx.Err() == nil {
			log.Printf("任务 #%d：检查运行 #%d 有没有中断时出错：%v", runs[i].TaskID, runs[i].ID, err)
		}
	}
	return nil
}

// reapRun 检查一条“运行中”或“排队中”的运行，中断了就收尾。
func (s *Service) reapRun(ctx context.Context, run *Run) error {
	t, err := s.Get(ctx, run.TaskID)
	if err != nil {
		return err
	}
	if alive, err := s.runAlive(ctx, t, run); err != nil || alive {
		return err
	}
	// 带条件地改，多个实例同时发现时只有一个收尾（和发通知）；刚好在这时开始跑、跑完的也不动
	res := s.db.WithContext(ctx).Model(&Run{}).Where("id = ? AND status = ?", run.ID, run.Status).Update("status", RunFailed)
	if res.Error != nil || res.RowsAffected == 0 {
		return res.Error
	}
	log.Printf("任务 #%d：运行 #%d 中断了，已收尾", t.ID, run.ID)
	interrupted := errors.New("服务重启，这次运行中断了")
	if run.Status == RunQueued {
		interrupted = errors.New("服务重启，这次运行没有开始")
		// 没排进队列时任务上还没记这次运行，补上，列表里看得到它没跑成
		s.db.WithContext(ctx).Model(&Task{}).Where("id = ? AND (last_run_id IS NULL OR last_run_id < ?)", t.ID, run.ID).Update("last_run_id", run.ID)
	}
	if t.Builtin != "" {
		s.FinishInvestigation(ctx, run.ID, 0, nil, 0, interrupted) // 故障调查的通知由故障服务发
		return nil
	}
	s.finishRun(ctx, t, run, nil, 0, interrupted)
	return nil
}

// runAlive 判断一次“运行中”或“排队中”的运行是不是还在跑、还会跑。
func (s *Service) runAlive(ctx context.Context, t *Task, run *Run) (bool, error) {
	if run.Status == RunQueued {
		if s.cfg.Queue == nil {
			return true, nil
		}
		kind, key := runJob(t, run)
		return s.cfg.Queue.Active(ctx, kind, key)
	}
	if t.Builtin != "" {
		// 故障调查的会话要等调查结束才记到运行上，只能看时间；重新排队的调查开始时会先把旧的那条记成中断（BeginInvestigation）。
		return s.now().Sub(*run.StartedAt) < time.Duration(t.TimeoutMinutes)*time.Minute+builtinGrace, nil
	}
	if run.ConversationID == nil {
		return false, nil // 会话在开始运行时马上就建，过了 reapGrace 还没有就是没建成
	}
	return s.asker.Answering(ctx, *run.ConversationID, reapGrace)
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
	// 同一个任务上一次还没跑完：这次不跑，记一笔（定时任务等下一次；一次性任务是上次运行期间改的时间到了，留着时间，等它跑完再跑）。
	var busy int64
	tx.Model(&Run{}).Where("task_id = ? AND status IN ?", t.ID, []string{RunQueued, RunRunning}).Count(&busy)
	if busy > 0 {
		if t.TriggerKind == TriggerOnce {
			return nil, &due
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
