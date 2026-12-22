package task

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
	"github.com/zed123-hub/simpleops-agent/internal/toolhabit"
)

// 本文件执行任务的一次运行：建运行会话、拼问题、在上限内让 Agent 查、读结论第一行判断正常与否、
// 记统计、按通知开关通知。

// handleRun 是后台队列里 task.run 的处理函数。
func (s *Service) handleRun(ctx context.Context, job *jobs.Job) error {
	var p runPayload
	if err := job.Decode(&p); err != nil {
		return jobs.Permanent(err)
	}
	run, err := s.GetRun(ctx, p.RunID)
	if errors.Is(err, ErrNotFound) {
		return jobs.Permanent(err) // 任务连同运行记录已经删了
	}
	if err != nil {
		return err
	}
	t, err := s.Get(ctx, run.TaskID)
	if errors.Is(err, ErrNotFound) {
		return jobs.Permanent(err)
	}
	if err != nil {
		return err
	}
	if run.Status != RunQueued {
		return nil // 已经跑完或中断了（队列租约过期后又交给我们）；没跑完的由 reapRuns 收尾，不在这里重跑，免得重复通知
	}
	if s.environmentGone(t) {
		// 环境是升级前删的，或者直接改了登记文件：这次不跑，任务停下来
		now := s.now()
		s.db.WithContext(ctx).Model(run).Updates(map[string]any{"status": RunSkipped, "error": environmentGoneText, "finished_at": now})
		_, err := s.PauseRemoved(ctx, inventory.Scope{ProjectID: t.ProjectID, Environment: t.Environment}, "系统")
		return err
	}
	s.execute(ctx, t, run)
	return nil
}

// execute 跑完一次运行（出错也会保存运行记录）。
func (s *Service) execute(ctx context.Context, t *Task, run *Run) {
	started := s.now()
	scope := inventory.Scope{ProjectID: t.ProjectID, Environment: t.Environment}
	loc := s.location(t.ProjectID, t.Environment)
	s.db.WithContext(ctx).Model(run).Updates(map[string]any{"status": RunRunning, "started_at": started})
	run.Status, run.StartedAt = RunRunning, &started

	// 任务指定的技能固定加载；“调查经验沉淀”以后在这里按签名补上匹配到的调查技能（现在不匹配）。
	skillIDs := append([]uint{}, t.SkillIDs...)
	skillIDs = append(skillIDs, s.cfg.Matcher.Match(ctx, run.Signature, scope)...)

	title := fmt.Sprintf("任务「%s」· %s", t.Name, started.In(loc).Format("01-02 15:04"))
	conv, err := s.asker.CreateTaskConversation(ctx, scope, title, uniqueIDs(skillIDs))
	if err != nil {
		s.finishRun(ctx, t, run, nil, 0, fmt.Errorf("新建运行会话失败: %w", err))
		return
	}
	run.ConversationID = &conv.ID
	s.db.WithContext(ctx).Model(run).Update("conversation_id", conv.ID)

	// 新故障等了一会儿才运行：期间又归并进来的告警、调查结论也带上。
	if run.EventData != nil && !run.EventData.Sample && strings.HasPrefix(run.EventRef, "incident:") && s.cfg.Events != nil {
		if fresh, ok := s.cfg.Events.RefreshIncidentEvent(ctx, *run.EventData); ok {
			fresh.Depth = run.EventData.Depth
			run.EventData = &fresh
			// 用结构体更新，事件内容才会按 JSON 存（单列 Update 不走序列化）。
			s.db.WithContext(ctx).Model(&Run{ID: run.ID}).Select("event_data").Updates(&Run{EventData: run.EventData})
		}
	}

	// 时长上限：快到点时停止继续查、写阶段性答复；本地模型不限时长，跑得久只提醒（agent/timelimit.go）。
	runCtx, cancel := agent.WithTimeLimit(ctx, time.Duration(t.TimeoutMinutes)*time.Minute, s.asker.UsesLocalModel(ctx, conv.ID))
	defer cancel()
	// 按任务学工具习惯：这个任务以前的运行答复引用过的工具，这次开头就带上（toolhabit 包）
	runCtx = toolhabit.WithKeys(runCtx, toolhabit.TaskKey(t.ID))
	calls := 0
	sink := func(e event.Event) {
		if e.Type == event.TypeDone {
			if d, ok := e.Data.(event.Done); ok {
				calls = d.Calls
			}
		}
	}
	question := buildQuestion(t, run, started, loc)
	reply, runErr := s.asker.AskWithLimits(runCtx, conv.ID, question, sink,
		agent.Limits{MaxIterations: t.MaxIterations, MaxTokens: t.MaxTokens, CrossEnv: t.CrossEnv})
	if runErr == nil && reply != nil && reply.Error != "" {
		runErr = errors.New(reply.Error)
	}
	s.finishRun(ctx, t, run, reply, calls, agent.TimeLimitError(runCtx, runErr))
}

// finishRun 保存运行结果、更新任务（一次性任务跑完就“已完成”；排队、运行期间又改了时间的留着，到点再跑），
// 再按通知开关通知，最后把“任务跑完”交给条件符合的别的事件任务。
func (s *Service) finishRun(ctx context.Context, t *Task, run *Run, reply *chat.Message, calls int, runErr error) {
	ctx = context.WithoutCancel(ctx)
	s.recordResult(run, reply, calls, runErr)
	if err := s.db.WithContext(ctx).Select("*").Omit("created_at").Updates(run).Error; err != nil {
		log.Printf("任务 #%d：保存运行 #%d 失败：%v", t.ID, run.ID, err)
	}
	if t.TriggerKind == TriggerOnce && run.Trigger != RunTrial {
		s.db.WithContext(ctx).Model(&Task{}).Where("id = ? AND status = ? AND next_run_at IS NULL", t.ID, StatusEnabled).
			Update("status", StatusDone)
	}
	s.notifyRun(ctx, t, run)
	s.emitFinished(ctx, t, run)
}

// recordResult 把答复、统计和结论判断写进运行记录（还没保存）。
func (s *Service) recordResult(run *Run, reply *chat.Message, calls int, runErr error) {
	now := s.now()
	run.FinishedAt = &now
	if run.StartedAt != nil {
		run.DurationMS = now.Sub(*run.StartedAt).Milliseconds()
	}
	run.Iterations = calls
	if reply != nil {
		run.Summary = strings.TrimSpace(reply.Content)
		run.AnswerMessageID = &reply.ID
		run.ModelName = reply.ModelName
		run.InputTokens, run.OutputTokens = reply.InputTokens, reply.OutputTokens
		run.ToolCalls, run.WastedToolCalls = toolStats(reply)
		run.SkillsUsed = skillsUsed(reply.Sources)
	}
	run.Verdict = parseVerdict(run.Summary)
	switch {
	case runErr != nil:
		run.Status, run.Error = RunFailed, runErr.Error()
		if run.Verdict == "" {
			run.Verdict = VerdictUnknown
		}
	case strings.HasPrefix(run.Summary, agent.PartialPrefix):
		run.Status = RunLimit
	default:
		run.Status = RunDone
	}
	if run.Verdict == "" {
		run.Verdict = VerdictUnknown // 第一行没写【正常】【异常】【无法判断】：当作无法判断（会通知，宁可多发一封）
	}
}

// toolStats 数工具调用次数和白查的次数：没有成功、或者查到的东西结论一条都没引用。
func toolStats(reply *chat.Message) (total, wasted int) {
	cited := map[string]bool{}
	if reply.Sources != nil {
		for _, id := range reply.Sources.Cited {
			cited[id] = true
		}
	}
	for _, st := range reply.Steps {
		if st.Tool == "load_skill" {
			continue // 加载技能不是查询
		}
		total++
		used := false
		for _, id := range st.EvidenceIDs {
			if cited[id] {
				used = true
				break
			}
		}
		if st.Status != string(evidence.StatusOK) || !used {
			wasted++
		}
	}
	return total, wasted
}

// skillsUsed 把答复里记的“用到的技能”换成运行记录的格式。
func skillsUsed(src *evidence.SourceReport) []SkillUsed {
	out := []SkillUsed{}
	if src == nil {
		return out
	}
	for _, sk := range src.Skills {
		how := sk.How
		switch sk.How {
		case evidence.SkillFromConversation:
			how = "specified"
		case evidence.SkillFromAuto:
			how = "auto"
		}
		out = append(out, SkillUsed{SkillID: sk.ID, Name: sk.Name, Version: sk.Version, How: how})
	}
	return out
}

// 结论第一行的标记。
var verdictMarks = []struct{ mark, verdict string }{
	{"【异常】", VerdictAbnormal},
	{"【无法判断】", VerdictUnknown},
	{"【正常】", VerdictNormal},
}

// parseVerdict 读结论开头的【正常】【异常】【无法判断】。阶段性答复前面的提示（引用块）跳过；
// 只看前 3 个有字的行，读不出来返回空（调用方当作无法判断）。
func parseVerdict(answer string) string {
	seen := 0
	for _, line := range strings.Split(answer, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ">") {
			continue
		}
		line = strings.TrimLeft(line, "#*- ")
		for _, m := range verdictMarks {
			if strings.HasPrefix(line, m.mark) || strings.HasPrefix(line, "**"+m.mark) {
				return m.verdict
			}
		}
		if seen++; seen >= 3 {
			break
		}
	}
	return ""
}

// buildQuestion 拼出交给 Agent 的问题（prompts/task/question.tmpl）：背景（哪个任务、为什么运行、现在几点）、
// 要做的事、结果格式、硬性要求。
func buildQuestion(t *Task, run *Run, now time.Time, loc *time.Location) string {
	type event struct {
		Kind, Title string
		Lines       []string // 事件详情，每行放进引用块（内容可能来自外部系统，和指令分开）
		Sample      bool     // 试跑用的样例
	}
	data := struct {
		Name, Trigger              string
		Time                       timeData
		Event                      *event
		Instructions, ResultFormat string
		Skills                     bool
	}{Name: t.Name, Trigger: run.TriggerDetail, Time: timeContext(now, loc),
		Instructions: t.Instructions, ResultFormat: t.ResultFormat, Skills: len(t.SkillIDs) > 0}
	if ev := run.EventData; ev != nil {
		data.Event = &event{Kind: eventKindName(ev.Kind), Title: ev.Title,
			Lines: strings.Split(strings.TrimSpace(ev.Details), "\n"), Sample: ev.Sample}
	}
	return prompts.Render("task/question.tmpl", data)
}

// timeData 是现在的时间和常用时间段（prompts/task/time-context.tmpl），让“上个月”“昨天”这类说法有准确的起止日期。
type timeData struct {
	Now, Zone, Weekday                       string
	Yesterday, WeekStart                     string
	LastWeekStart, LastWeekEnd               string
	MonthStart, LastMonthStart, LastMonthEnd string
}

// timeContext 算出现在的时间和常用时间段（按环境时区，周一开始算一周）。
func timeContext(now time.Time, loc *time.Location) timeData {
	local := now.In(loc)
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	weekStart := day.AddDate(0, 0, -(isoWeekday(day) - 1))
	monthStart := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, loc)
	lastMonthStart := monthStart.AddDate(0, -1, 0)
	d := func(t time.Time) string { return t.Format("2006-01-02") }
	return timeData{
		Now: local.Format("2006-01-02 15:04"), Zone: loc.String(), Weekday: weekdayNames[isoWeekday(local)],
		Yesterday: d(day.AddDate(0, 0, -1)), WeekStart: d(weekStart),
		LastWeekStart: d(weekStart.AddDate(0, 0, -7)), LastWeekEnd: d(weekStart.AddDate(0, 0, -1)),
		MonthStart: d(monthStart), LastMonthStart: d(lastMonthStart), LastMonthEnd: d(monthStart.AddDate(0, 0, -1)),
	}
}
