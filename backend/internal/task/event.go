package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
)

// 本文件是事件触发的任务：某件事发生时运行任务。
//
// 事件从哪里来：故障服务（新故障、恢复后又发生、已解决）、任务服务自己（别的任务跑完）、
// 外部 job 推送（见 hooks.go）。事件进来后找同一环境里已启用、条件符合的事件任务，
// 每个任务建一条运行记录排进“事件任务”处理器（和定时任务分开，月报跑得久也不挡事件任务）。
//
// 护栏和定时任务一样：先试跑、看过结果再启用；同一任务上一次没跑完就跳过这次；每天自动运行有次数上限，
// 超出的事件只记录不执行（防止事件风暴把 token 烧光）。“任务跑完”触发别的任务时，一环套一环最多 3 层。

// 事件种类（EventSpec.Kind、Event.Kind）。
const (
	EventIncidentNew      = "incident_new"      // 新故障（告警归并之后，同一根因只触发一次）
	EventIncidentRefire   = "incident_refire"   // 故障恢复后又发生（和自动重新调查同一条件：同一故障 4 小时最多一次）
	EventIncidentResolved = "incident_resolved" // 故障已解决（人填了原因）
	EventTaskFinished     = "task_finished"     // 别的任务跑完
	EventJob              = "job"               // 项目自己的 job 推送了结果（发布、备份、批处理……）
)

// EventKinds 是页面上能选的事件种类，顺序就是下拉框的顺序。
var EventKinds = []struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}{
	{EventIncidentNew, "新故障"},
	{EventIncidentRefire, "故障恢复后又发生"},
	{EventIncidentResolved, "故障已解决"},
	{EventTaskFinished, "别的任务跑完"},
	{EventJob, "外部 job 推送结果"},
}

// eventKindName 返回事件种类的中文。
func eventKindName(kind string) string {
	for _, k := range EventKinds {
		if k.ID == kind {
			return k.Name
		}
	}
	return kind
}

// maxChainDepth 是“任务跑完 → 触发别的任务”最多套几层，防止 A 触发 B、B 又触发 A 这样转圈。
const maxChainDepth = 3

// EventSpec 是事件任务的条件（存在 tasks.event_spec）。只有和 Kind 相关的字段有用。
type EventSpec struct {
	Kind string `json:"kind"`
	// 故障类事件：最低级别（空 = 任何级别，warning = 警告及以上，critical = 只要严重）、告警名（可以用 * 通配，空 = 任何）。
	MinSeverity string `json:"min_severity,omitempty"`
	AlertName   string `json:"alert_name,omitempty"`
	// 别的任务跑完：哪个任务（必填，同一环境），什么结果才触发（abnormal = 异常、无法判断、失败、到达上限，默认；any = 每次）。
	TaskID uint   `json:"task_id,omitempty"`
	On     string `json:"on,omitempty"`
	// 外部 job：哪个推送入口（必填），什么结果才触发（空 = 任何，failed = 失败，success = 成功）。
	HookID    string `json:"hook_id,omitempty"`
	JobStatus string `json:"job_status,omitempty"`
}

// Event 是一件发生了的事。Details 是交给 Agent 的事件内容（Markdown 列表，已经截短），也保存在运行记录里。
type Event struct {
	Kind        string `json:"kind"`
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	Ref         string `json:"ref"`   // 事件对象：incident:5、run:12、hook:deploy
	Title       string `json:"title"` // 一句话：故障 #5「磁盘使用率超过 90%」（严重）
	// 故障类事件
	Severity  string `json:"severity,omitempty"`
	AlertName string `json:"alert_name,omitempty"`
	// 任务跑完
	TaskID uint   `json:"task_id,omitempty"`
	Result string `json:"result,omitempty"` // normal / abnormal / unknown / failed / limit
	// 外部 job
	HookID    string `json:"hook_id,omitempty"`
	JobStatus string `json:"job_status,omitempty"` // 归一化后：success / failed / other
	Details   string `json:"details"`
	Depth     int    `json:"depth,omitempty"`
	Sample    bool   `json:"sample,omitempty"` // 试跑时没有真实事件，用的样例
	// Delay 是过多久再运行（新故障等同一批告警到齐，和自动调查一样），不保存。
	Delay time.Duration `json:"-"`
}

// severityRank 把告警级别排个序，用来比较“警告及以上”。
func severityRank(sev string) int {
	switch strings.ToLower(sev) {
	case "critical", "error", "high", "page":
		return 3
	case "warning", "warn", "medium":
		return 2
	case "info", "low":
		return 1
	}
	return 0
}

// abnormalResult 判断任务结果算不算“异常”（异常、无法判断、失败、到达上限）。
func abnormalResult(result string) bool { return result != VerdictNormal }

// Match 判断事件符不符合条件。
func (sp EventSpec) Match(ev Event) bool {
	if sp.Kind != ev.Kind {
		return false
	}
	switch sp.Kind {
	case EventIncidentNew, EventIncidentRefire, EventIncidentResolved:
		if sp.MinSeverity != "" && severityRank(ev.Severity) < severityRank(sp.MinSeverity) {
			return false
		}
		return sp.AlertName == "" || globMatch(sp.AlertName, ev.AlertName)
	case EventTaskFinished:
		if sp.TaskID != ev.TaskID {
			return false
		}
		return sp.On == "any" || abnormalResult(ev.Result)
	case EventJob:
		if sp.HookID != ev.HookID {
			return false
		}
		return sp.JobStatus == "" || sp.JobStatus == ev.JobStatus
	}
	return false
}

// globMatch：pattern 里的 * 匹配任意字符，不区分大小写。
func globMatch(pattern, s string) bool {
	re := "(?i)^" + strings.ReplaceAll(regexp.QuoteMeta(strings.TrimSpace(pattern)), `\*`, ".*") + "$"
	ok, err := regexp.MatchString(re, s)
	return err == nil && ok
}

// checkSpec 校验页面提交的事件条件。selfID 是正在修改的任务（新建时为 0）。
func (s *Service) checkSpec(ctx context.Context, scope inventory.Scope, in *EventSpec, selfID uint) (*EventSpec, error) {
	if in == nil {
		return nil, fmt.Errorf("%w：事件触发的任务要选是什么事件", ErrInvalid)
	}
	sp := EventSpec{Kind: in.Kind}
	switch in.Kind {
	case EventIncidentNew, EventIncidentRefire, EventIncidentResolved:
		switch in.MinSeverity {
		case "", "warning", "critical":
			sp.MinSeverity = in.MinSeverity
		default:
			return nil, fmt.Errorf("%w：最低级别只能是空（任何）、warning、critical", ErrInvalid)
		}
		sp.AlertName = strings.TrimSpace(in.AlertName)
		if utf8.RuneCountInString(sp.AlertName) > 200 {
			return nil, fmt.Errorf("%w：告警名最多 200 个字", ErrInvalid)
		}
	case EventTaskFinished:
		if in.TaskID == 0 {
			return nil, fmt.Errorf("%w：要选是哪个任务跑完", ErrInvalid)
		}
		if in.TaskID == selfID {
			return nil, fmt.Errorf("%w：任务不能由自己跑完来触发", ErrInvalid)
		}
		other, err := s.Get(ctx, in.TaskID)
		if err != nil || other.ProjectID != scope.ProjectID || other.Environment != scope.Environment || other.Builtin != "" {
			return nil, fmt.Errorf("%w：任务 #%d 不在这个环境里（只能选同一环境的普通任务）", ErrInvalid, in.TaskID)
		}
		switch in.On {
		case "", "abnormal":
			sp.On = "abnormal"
		case "any":
			sp.On = "any"
		default:
			return nil, fmt.Errorf("%w：触发条件只能是 abnormal（结果异常时）或 any（每次）", ErrInvalid)
		}
		sp.TaskID = in.TaskID
	case EventJob:
		hook, err := s.hookByID(ctx, scope, in.HookID)
		if err != nil {
			return nil, fmt.Errorf("%w：推送入口“%s”不存在，先在任务页的“推送入口”里新建", ErrInvalid, in.HookID)
		}
		switch in.JobStatus {
		case "", "failed", "success":
			sp.JobStatus = in.JobStatus
		default:
			return nil, fmt.Errorf("%w：job 结果只能是空（任何）、failed、success", ErrInvalid)
		}
		sp.HookID = hook.HookID
	default:
		return nil, fmt.Errorf("%w：事件只能是 incident_new、incident_refire、incident_resolved、task_finished、job", ErrInvalid)
	}
	return &sp, nil
}

// Emit 处理一个事件：同一环境里已启用、条件符合的事件任务各运行一次（或者记一条“没执行”）。
// 由故障服务、外部推送和任务服务自己调用；出错只记日志，不影响调用方。返回排上队和没执行的次数。
func (s *Service) Emit(ctx context.Context, ev Event) (queued, skipped int) {
	if ev.Depth > maxChainDepth {
		log.Printf("任务事件 %s（%s）：已经连着触发了 %d 层，不再触发别的任务", ev.Kind, ev.Ref, ev.Depth)
		return 0, 0
	}
	var list []Task
	if err := s.db.WithContext(ctx).Where("project_id = ? AND environment = ? AND trigger_kind = ? AND status = ? AND builtin = ''",
		ev.ProjectID, ev.Environment, TriggerEvent, StatusEnabled).Order("id").Find(&list).Error; err != nil {
		log.Printf("任务事件 %s：查事件任务失败：%v", ev.Kind, err)
		return 0, 0
	}
	for i := range list {
		t := &list[i]
		if t.EventSpec == nil || !t.EventSpec.Match(ev) {
			continue
		}
		if ev.Kind == EventTaskFinished && ev.TaskID == t.ID {
			continue
		}
		run, err := s.fireEvent(ctx, t, ev)
		switch {
		case err != nil:
			log.Printf("任务 #%d：处理事件 %s 失败：%v", t.ID, ev.Ref, err)
		case run.Status == RunQueued:
			queued++
		default:
			skipped++
		}
	}
	return queued, skipped
}

// fireEvent 为一个事件任务建运行记录：上一次没跑完、到了每天上限的记“没执行”，否则排进事件任务队列。
func (s *Service) fireEvent(ctx context.Context, t *Task, ev Event) (*Run, error) {
	var run *Run
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 锁住任务这一行：同一任务同时来的几个事件逐个判断“正在运行”“每天上限”，不会都挤进去。
		var locked Task
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, t.ID).Error; err != nil {
			return err
		}
		if locked.Status != StatusEnabled {
			return errors.New("任务已经不是启用状态")
		}
		run = s.newEventRun(&locked, RunEvent, "事件："+ev.Title, "事件", ev)
		now := s.now()
		var busy int64
		tx.Model(&Run{}).Where("task_id = ? AND status IN ?", t.ID, []string{RunQueued, RunRunning}).Count(&busy)
		if busy > 0 {
			run.Status, run.Error, run.FinishedAt = RunSkipped, "上一次运行还没结束，这次事件没执行", &now
			return tx.Create(run).Error
		}
		if n, limited := s.overDailyLimit(tx, &locked, now); limited {
			run.Status, run.FinishedAt = RunSkipped, &now
			run.Error = fmt.Sprintf("今天已经自动运行了 %d 次，到达每天最多 %d 次的上限，这次事件只记录不执行", n, locked.DailyLimit)
			return tx.Create(run).Error
		}
		return tx.Create(run).Error
	})
	if err != nil {
		return nil, err
	}
	if run.Status == RunQueued {
		if err := s.enqueueAfter(ctx, t, run, ev.Delay); err != nil {
			return run, err
		}
	} else {
		s.db.WithContext(ctx).Model(&Task{}).Where("id = ?", t.ID).Update("last_run_id", run.ID)
	}
	return run, nil
}

// overDailyLimit 数今天（环境时区的自然日）自动运行了几次，到上限返回 true。手动运行和试跑不算。
func (s *Service) overDailyLimit(tx *gorm.DB, t *Task, now time.Time) (int64, bool) {
	loc := s.location(t.ProjectID, t.Environment)
	local := now.In(loc)
	dayStart := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	var today int64
	tx.Model(&Run{}).Where("task_id = ? AND created_at >= ? AND trigger IN ? AND status <> ?", t.ID, dayStart,
		[]string{RunSchedule, RunCatchup, RunOnce, RunEvent}, RunSkipped).Count(&today)
	return today, int(today) >= t.DailyLimit
}

// newEventRun 准备一条带事件内容的运行记录（还没保存）。
func (s *Service) newEventRun(t *Task, trigger, detail, by string, ev Event) *Run {
	run := s.newRun(t, trigger, detail, by, nil)
	run.EventKind, run.EventRef, run.ChainDepth = ev.Kind, ev.Ref, ev.Depth
	run.EventData = &ev
	return run
}

// sampleEvent 找试跑用的事件：最近一次同类事件；没有就用一条样例（标明不是真的）。
func (s *Service) sampleEvent(ctx context.Context, t *Task) Event {
	sp := *t.EventSpec
	scope := inventory.Scope{ProjectID: t.ProjectID, Environment: t.Environment}
	// 1. 之前别的事件任务收到过的同类事件
	var runs []Run
	s.db.WithContext(ctx).Where("project_id = ? AND environment = ? AND event_kind = ? AND event_data IS NOT NULL",
		t.ProjectID, t.Environment, sp.Kind).Order("id DESC").Limit(20).Find(&runs)
	for _, r := range runs {
		if r.EventData != nil && !r.EventData.Sample && sp.Match(*r.EventData) {
			ev := *r.EventData
			ev.Depth = 0
			return ev
		}
	}
	// 2. 各来源自己找最近一次
	switch sp.Kind {
	case EventIncidentNew, EventIncidentRefire, EventIncidentResolved:
		if s.cfg.Events != nil {
			if ev, ok := s.cfg.Events.LatestIncidentEvent(ctx, scope, sp.Kind, func(e Event) bool { return sp.Match(e) }); ok {
				return ev
			}
		}
	case EventTaskFinished:
		var last Run
		err := s.db.WithContext(ctx).Where("task_id = ? AND trigger <> ? AND status IN ?", sp.TaskID, RunTrial,
			[]string{RunDone, RunLimit, RunFailed}).Order("id DESC").First(&last).Error
		if err == nil {
			if other, err := s.Get(ctx, sp.TaskID); err == nil {
				if ev := s.finishedEvent(other, &last); sp.Match(ev) || sp.On == "abnormal" {
					return ev
				}
			}
		}
	case EventJob:
		// 入口只存最近一次推送；它不符合条件（例如条件是“失败时”，最近一次是成功）就用样例
		if hook, err := s.hookByID(ctx, scope, sp.HookID); err == nil && hook.LastPayload != nil {
			var p JobPayload
			if json.Unmarshal([]byte(*hook.LastPayload), &p) == nil {
				if ev := hookEvent(hook, p); sp.Match(ev) {
					return ev
				}
			}
		}
	}
	// 3. 样例
	return sampleFor(t, sp)
}

// sampleFor 造一条样例事件（试跑时环境里还没发生过这类事件）。
func sampleFor(t *Task, sp EventSpec) Event {
	ev := Event{Kind: sp.Kind, ProjectID: t.ProjectID, Environment: t.Environment, Ref: "sample", Sample: true}
	switch sp.Kind {
	case EventTaskFinished:
		ev.TaskID, ev.Result = sp.TaskID, VerdictAbnormal
		ev.Title = fmt.Sprintf("任务 #%d 跑完（样例：结果异常）", sp.TaskID)
		ev.Details = "- 任务：#" + fmt.Sprint(sp.TaskID) + "\n- 结果：异常（样例）\n- 结论：（样例，没有真实结论）"
	case EventJob:
		ev.HookID, ev.JobStatus = sp.HookID, "failed"
		if sp.JobStatus == "success" {
			ev.JobStatus = "success"
		}
		ev.Title = fmt.Sprintf("推送入口 %s：样例 job（%s）", sp.HookID, ev.JobStatus)
		ev.Details = "- 推送入口：" + sp.HookID + "\n- job：样例\n- 结果：" + ev.JobStatus + "（样例）"
	default:
		ev.Severity, ev.AlertName = "warning", "SampleAlert"
		if sp.MinSeverity == "critical" {
			ev.Severity = "critical"
		}
		if sp.AlertName != "" && !strings.Contains(sp.AlertName, "*") {
			ev.AlertName = sp.AlertName
		}
		ev.Title = "样例故障（" + eventKindName(sp.Kind) + "）"
		ev.Details = "- 故障：样例（这个环境还没有发生过这类故障）\n- 告警：" + ev.AlertName + "（" + ev.Severity + "）"
	}
	return ev
}

// finishedEvent 把一次跑完的运行写成“任务跑完”事件，交给条件符合的别的任务。
func (s *Service) finishedEvent(t *Task, run *Run) Event {
	result := run.Verdict
	switch run.Status {
	case RunFailed:
		result = "failed"
	case RunLimit:
		result = "limit"
	}
	resultName := map[string]string{VerdictNormal: "正常", VerdictAbnormal: "异常", VerdictUnknown: "无法判断", "failed": "失败", "limit": "到达上限"}[result]
	var d strings.Builder
	fmt.Fprintf(&d, "- 任务：#%d「%s」\n- 这次运行：#%d（%s）\n- 结果：%s\n", t.ID, t.Name, run.ID, run.TriggerDetail, resultName)
	if run.Error != "" {
		fmt.Fprintf(&d, "- 出错：%s\n", cutText(agent.ErrorSummary(run.Error), 300))
	}
	if run.Summary != "" {
		fmt.Fprintf(&d, "- 结论：\n\n%s\n", indent(cutText(run.Summary, 2000)))
	}
	return Event{
		Kind: EventTaskFinished, ProjectID: t.ProjectID, Environment: t.Environment,
		Ref: fmt.Sprintf("run:%d", run.ID), Title: fmt.Sprintf("任务 #%d「%s」跑完（%s）", t.ID, t.Name, resultName),
		TaskID: t.ID, Result: result, Details: d.String(), Depth: run.ChainDepth + 1,
	}
}

// emitFinished 运行结束后，把“任务跑完”交给条件符合的别的任务（试跑、没执行的不算；内置任务不发）。
func (s *Service) emitFinished(ctx context.Context, t *Task, run *Run) {
	if run.Trigger == RunTrial || run.Status == RunSkipped || t.Builtin != "" {
		return
	}
	s.Emit(ctx, s.finishedEvent(t, run))
}

// cutText 把文字截到 n 个字以内。
func cutText(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "……（已截短）"
}

// indent 给多行文字每行前面加 4 个空格（放在列表项下面）。
func indent(s string) string {
	return "    " + strings.ReplaceAll(strings.TrimSpace(s), "\n", "\n    ")
}

// EventSource 是事件来源给任务服务提供的帮助（故障服务实现，app 里接上）：
// 运行时刷新事件内容（新故障等了一分钟，期间又归并进来的告警也要带上）、试跑时找最近一次故障事件。
type EventSource interface {
	RefreshIncidentEvent(ctx context.Context, ev Event) (Event, bool)
	LatestIncidentEvent(ctx context.Context, scope inventory.Scope, kind string, match func(Event) bool) (Event, bool)
}

// JobRunEvent 是“运行一次事件任务”的后台任务种类（和定时任务分两个处理器）。
const JobRunEvent = "task.run.event"

// enqueueAfter 把运行排进队列，过 delay 再执行。事件任务和定时 / 一次性任务排在不同的处理器。
func (s *Service) enqueueAfter(ctx context.Context, t *Task, run *Run, delay time.Duration) error {
	updates := map[string]any{"last_run_id": run.ID}
	if run.Trigger == RunTrial {
		updates["trial_run_id"] = run.ID
	}
	s.db.WithContext(ctx).Model(&Task{}).Where("id = ?", t.ID).Updates(updates)
	kind, key := runJob(t, run)
	worker := s.worker
	if t.TriggerKind == TriggerEvent {
		worker = s.eventWorker
	}
	err := s.cfg.Queue.Enqueue(ctx, kind, runPayload{RunID: run.ID}, jobs.Dedupe(key), jobs.MaxAttempts(2), jobs.Delay(delay))
	if err != nil {
		ctx = context.WithoutCancel(ctx) // 可能就是请求被取消才没排上，收尾照样做完
		s.db.WithContext(ctx).Model(run).Updates(map[string]any{"status": RunFailed, "error": "排队失败：" + err.Error(), "finished_at": s.now()})
		if t.TriggerKind == TriggerOnce && t.NextRunAt != nil {
			// 建运行记录时已经清掉了一次性任务的时间，没排上就放回去，到点（或下次调度）再跑
			s.db.WithContext(ctx).Model(&Task{}).Where("id = ? AND next_run_at IS NULL", t.ID).Update("next_run_at", t.NextRunAt)
		}
		return fmt.Errorf("任务排队失败: %w", err)
	}
	if worker != nil {
		worker.Wake()
	}
	return nil
}

// runJob 返回一次运行在后台队列里的任务种类和去重键。
func runJob(t *Task, run *Run) (kind, key string) {
	kind = JobRun
	if t.TriggerKind == TriggerEvent {
		kind = JobRunEvent
	}
	return kind, fmt.Sprintf("task-run:%d", run.ID)
}
