package task

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// 本文件是内置任务“新故障自动调查”：以前写死在故障服务里的自动调查，现在每个环境显示成一个任务。
//
// 调查本身还是故障服务在做（调查会话、问题、通知都和以前一样，见 incident/service.go），任务这边管三件事：
//   - 开关：暂停这个任务 = 这个环境的新故障不再自动调查（告警来源自己的“不自动调查”照样有效）。
//   - 上限：三项上限（轮数、token、分钟）和每天最多自动调查几次，在任务页上改。
//   - 记录：每次调查记一条运行（统计和普通任务一样），以后“调查经验沉淀”拿它比较同类故障越查越快没有。
//
// 内置任务不能删除、不能改要做的事和触发条件；人在故障页面点“重新调查”不受“每天最多”限制，也不算次数。

// BuiltinInvestigation 是内置任务“新故障自动调查”的标识（Task.Builtin）。
const BuiltinInvestigation = "investigation"

// builtinDailyLimit 是内置任务默认每天最多自动调查几次（告警归并之后，一个环境一天 50 条新故障已经很多了，
// 再多多半是告警规则出了问题，省 token 要紧，超出的故障照样建、照样发“新故障”通知，只是不自动调查）。
const builtinDailyLimit = 50

const investigationName = "新故障自动调查"

// investigationInstructions 是内置任务“新故障自动调查”的说明（prompts/task/builtin-investigation.md）。
var investigationInstructions = prompts.Text("task/builtin-investigation.md")

// ensureBuiltin 返回环境的内置任务，还没有就建一个（启用，上限取故障调查的设置）。
// 多个请求同时建时靠唯一索引 tasks_builtin 只留一个。
func (s *Service) ensureBuiltin(ctx context.Context, scope inventory.Scope) (*Task, error) {
	var t Task
	err := s.db.WithContext(ctx).Where("project_id = ? AND environment = ? AND builtin = ?",
		scope.ProjectID, scope.Environment, BuiltinInvestigation).First(&t).Error
	if err == nil {
		return &t, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	if _, err := s.inventory.Environment(scope); err != nil {
		return nil, err
	}
	t = Task{
		ProjectID: scope.ProjectID, Environment: scope.Environment, Name: investigationName,
		Instructions: investigationInstructions, SkillIDs: []uint{}, TriggerKind: TriggerEvent,
		EventSpec:     &EventSpec{Kind: EventIncidentNew},
		MaxIterations: s.cfg.Defaults.MaxIterations, MaxTokens: s.cfg.Defaults.MaxTokens, TimeoutMinutes: s.cfg.Defaults.TimeoutMinutes,
		// 通知就是故障通知（按环境的通知规则发），任务自己不勾通知方式。
		NotifyMode: NotifyAlways, NotifyTargets: []notify.Target{}, DailyLimit: builtinDailyLimit, Status: StatusEnabled, Builtin: BuiltinInvestigation,
		Owner: "系统", CreatedBy: "系统", UpdatedBy: "系统",
	}
	if err := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&t).Error; err != nil {
		return nil, err
	}
	if t.ID != 0 {
		return &t, nil
	}
	// 别的请求刚建好（唯一索引拦住了这次）
	var existing Task
	err = s.db.WithContext(ctx).Where("project_id = ? AND environment = ? AND builtin = ?",
		scope.ProjectID, scope.Environment, BuiltinInvestigation).First(&existing).Error
	return &existing, err
}

// updateBuiltin 修改内置任务：只能改三项上限和每天最多次数，别的保持不变。
func (s *Service) updateBuiltin(ctx context.Context, t *Task, in Input, by string) (*Task, error) {
	pick := func(v, cur, hi int, what string) (int, error) {
		if v == 0 {
			v = cur
		}
		if v < 1 || v > hi {
			return 0, fmt.Errorf("%w：%s只能是 1～%d", ErrInvalid, what, hi)
		}
		return v, nil
	}
	var err error
	if t.MaxIterations, err = pick(in.MaxIterations, t.MaxIterations, maxIterationsLimit, "最多轮数"); err != nil {
		return nil, err
	}
	if t.TimeoutMinutes, err = pick(in.TimeoutMinutes, t.TimeoutMinutes, maxTimeoutMinutes, "最长分钟数"); err != nil {
		return nil, err
	}
	if t.DailyLimit, err = pick(in.DailyLimit, t.DailyLimit, maxDailyLimit, "每天最多运行次数"); err != nil {
		return nil, err
	}
	if t.MaxTokens, err = pickTokens(in.MaxTokens, t.MaxTokens); err != nil { // 没填就不改
		return nil, err
	}
	t.UpdatedBy = by
	err = s.db.WithContext(ctx).Model(&Task{}).Where("id = ?", t.ID).Updates(map[string]any{
		"max_iterations": t.MaxIterations, "max_tokens": t.MaxTokens, "timeout_minutes": t.TimeoutMinutes,
		"daily_limit": t.DailyLimit, "updated_by": by,
	}).Error
	if err != nil {
		return nil, fmt.Errorf("保存任务失败: %w", err)
	}
	return s.Get(ctx, t.ID)
}

// AutoInvestigation 告诉故障服务这个环境现在自动调查开没开（新故障建好时先看一眼，暂停了就不排队）。
// 关着时返回写在故障时间线上的原因。
func (s *Service) AutoInvestigation(ctx context.Context, scope inventory.Scope) (bool, string) {
	t, err := s.ensureBuiltin(ctx, scope)
	if err != nil {
		log.Printf("任务：读 %s 的内置任务失败（照常自动调查）：%v", scope.ResourceRef(""), err)
		return true, ""
	}
	if t.Status != StatusEnabled {
		return false, "内置任务“新故障自动调查”已暂停（任务页可以重新启用），需要时在故障页面点“开始调查”"
	}
	return true, ""
}

// InvestigationLimitReached 看一眼今天的自动调查次数用完没有，用完了返回原因。只给“新故障”通知用（不要说会调查）；
// 真正把关的是 BeginInvestigation，它还会记一条没执行的运行。
func (s *Service) InvestigationLimitReached(ctx context.Context, scope inventory.Scope) string {
	t, err := s.ensureBuiltin(ctx, scope)
	if err != nil {
		return ""
	}
	n, limited := s.overDailyLimit(s.db.WithContext(ctx), t, s.now())
	if !limited {
		return ""
	}
	return dailyLimitReason(n, t.DailyLimit)
}

// dailyLimitReason 是到了每天上限时写给人看的原因。
func dailyLimitReason(n int64, limit int) string {
	return fmt.Sprintf("今天已经自动调查了 %d 次，到达内置任务“新故障自动调查”每天最多 %d 次的上限，"+
		"这条没有自动调查（需要时在故障页面点“开始调查”，上限可以在任务页改）", n, limit)
}

// InvestigationPlan 是一次调查开始前问到的安排。
type InvestigationPlan struct {
	RunID   uint          // 这次调查的运行记录（不调查时为 0）
	Allowed bool          // false = 不调查（内置任务暂停了、到了每天上限），原因见 Reason
	Reason  string        // 不调查的原因，写在故障时间线上
	Limits  agent.Limits  // 轮数、token 上限（token 可以不限）
	Timeout time.Duration // 最长多久
}

// BeginInvestigation 在故障服务开始一次调查前调用：按内置任务的设置决定能不能调查、用多大的上限，
// 能调查就在内置任务名下建一条“运行中”的运行记录。
// manual 为 true 表示有人在故障页面点的（不看暂停、不受每天上限、不算次数）。
// ev 是这次调查的故障事件，detail 是运行记录上写的“为什么调查”，by 是点按钮的人（自动调查为空）。
func (s *Service) BeginInvestigation(ctx context.Context, scope inventory.Scope, ev Event, detail string, manual bool, by string) (InvestigationPlan, error) {
	t, err := s.ensureBuiltin(ctx, scope)
	if err != nil {
		return InvestigationPlan{}, err
	}
	plan := InvestigationPlan{
		Allowed: true,
		Limits:  agent.Limits{MaxIterations: t.MaxIterations, MaxTokens: t.MaxTokens},
		Timeout: time.Duration(t.TimeoutMinutes) * time.Minute,
	}
	trigger, who := RunEvent, "故障调查"
	if manual {
		trigger, who = RunManual, by
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var locked Task
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, t.ID).Error; err != nil {
			return err
		}
		now := s.now()
		// 同一条故障上次调查到一半服务重启了：那条运行记成中断。
		tx.Model(&Run{}).Where("task_id = ? AND event_ref = ? AND status IN ?", t.ID, ev.Ref, []string{RunQueued, RunRunning}).
			Updates(map[string]any{"status": RunFailed, "error": "服务重启，这次调查中断了（已重新开始调查）", "finished_at": now})
		run := s.newEventRun(&locked, trigger, detail, who, ev)
		run.Signature = investigationSignature(ev)
		if !manual {
			if locked.Status != StatusEnabled {
				plan.Allowed, plan.Reason = false, "内置任务“新故障自动调查”已暂停（任务页可以重新启用），需要时在故障页面点“开始调查”"
				return nil
			}
			if n, limited := s.overDailyLimit(tx, &locked, now); limited {
				plan.Allowed, plan.Reason = false, dailyLimitReason(n, locked.DailyLimit)
				run.Status, run.Error, run.FinishedAt = RunSkipped, plan.Reason, &now
				if err := tx.Create(run).Error; err != nil {
					return err
				}
				return tx.Model(&Task{}).Where("id = ?", t.ID).Update("last_run_id", run.ID).Error
			}
		}
		run.Status, run.StartedAt = RunRunning, &now
		if err := tx.Create(run).Error; err != nil {
			return err
		}
		plan.RunID = run.ID
		return tx.Model(&Task{}).Where("id = ?", t.ID).Update("last_run_id", run.ID).Error
	})
	if err != nil {
		return InvestigationPlan{}, err
	}
	return plan, nil
}

// investigationSignature 是调查的签名：同一告警名的故障算一类（“调查经验沉淀”按它比较、匹配技能）。
func investigationSignature(ev Event) string {
	if ev.AlertName == "" {
		return "alert:"
	}
	return "alert:" + strings.ToLower(ev.AlertName)
}

// FinishInvestigation 在故障服务调查结束时调用：记结论和统计。通知由故障服务按“调查完成”规则发，这里不发。
func (s *Service) FinishInvestigation(ctx context.Context, runID uint, conversationID uint, reply *chat.Message, calls int, runErr error) {
	if runID == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	run, err := s.GetRun(ctx, runID)
	if err != nil {
		log.Printf("内置任务：找不到调查的运行记录 #%d：%v", runID, err)
		return
	}
	if conversationID != 0 {
		run.ConversationID = &conversationID
	}
	s.recordResult(run, reply, calls, runErr)
	run.Verdict = "" // 故障调查的结论不写【正常】【异常】，不判断
	run.NotifyResult = "按环境通知规则里的“调查完成”发送，结果见故障时间线"
	if err := s.db.WithContext(ctx).Select("*").Omit("created_at").Updates(run).Error; err != nil {
		log.Printf("内置任务：保存调查运行 #%d 失败：%v", run.ID, err)
	}
}
