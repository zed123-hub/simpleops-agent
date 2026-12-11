package task

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
)

// 本文件是任务结果的通知：按任务的通知开关决定发不发，按环境的通知规则（事件“任务结果”）决定发到哪里。
// 通知由程序发，不是模型能调用的工具。

// shouldNotify 判断这次运行要不要通知。试跑从不通知；“只在异常时”：异常、无法判断、失败、到达上限都发。
func shouldNotify(mode string, run *Run) bool {
	if run.Trigger == RunTrial || run.Status == RunSkipped {
		return false
	}
	switch mode {
	case NotifyAlways:
		return true
	case NotifyAbnormal:
		return run.Verdict != VerdictNormal || run.Status == RunFailed || run.Status == RunLimit
	}
	return false
}

// resultText 是运行结果的说法，例如“异常”“失败”“正常（到达上限）”。
func resultText(run *Run) string {
	verdict := map[string]string{VerdictNormal: "正常", VerdictAbnormal: "异常", VerdictUnknown: "无法判断"}[run.Verdict]
	switch run.Status {
	case RunFailed:
		return "失败"
	case RunLimit:
		return verdict + "（到达上限，阶段性结论）"
	}
	return verdict
}

// notifyRun 按通知开关和环境规则发通知，结果记在运行记录上。
func (s *Service) notifyRun(ctx context.Context, t *Task, run *Run) {
	if !shouldNotify(t.NotifyMode, run) {
		// 正式运行没发通知也写明原因，免得以为通知坏了（试跑、没执行的不写）。
		if run.Trigger != RunTrial && run.Status != RunSkipped {
			reason := "任务设为不通知"
			if t.NotifyMode == NotifyAbnormal {
				reason = "结论正常，按“只在异常时通知”没有发送"
			}
			s.saveNotify(ctx, run, nil, reason)
		}
		return
	}
	if s.notifier == nil {
		s.saveNotify(ctx, run, nil, "没有配置通知，没有发送")
		return
	}
	scope := inventory.Scope{ProjectID: t.ProjectID, Environment: t.Environment}
	sendCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	deliveries := s.notifier.Dispatch(sendCtx, scope.ProjectID, scope.Environment, s.buildMessage(t, run))
	if len(deliveries) == 0 {
		s.saveNotify(ctx, run, nil, "这个环境没有设置“任务结果”的通知规则（资源管理 › 环境 › 通知规则），没有发送")
		return
	}
	var sent, failed []string
	for _, d := range deliveries {
		if d.OK() {
			sent = append(sent, d.Label())
		} else {
			failed = append(failed, d.Label()+"："+d.Error)
		}
	}
	var parts []string
	if len(sent) > 0 {
		parts = append(parts, "已通知："+strings.Join(sent, "；"))
	}
	if len(failed) > 0 {
		parts = append(parts, "通知失败："+strings.Join(failed, "；"))
	}
	var at *time.Time
	if len(sent) > 0 {
		now := s.now()
		at = &now
	}
	s.saveNotify(ctx, run, at, strings.Join(parts, "。"))
}

func (s *Service) saveNotify(ctx context.Context, run *Run, at *time.Time, result string) {
	run.NotifiedAt, run.NotifyResult = at, result
	s.db.WithContext(ctx).Model(run).Updates(map[string]any{"notified_at": at, "notify_result": result})
}

// link 返回这次运行的页面地址，没有配置 PublicURL 时为空。
func (s *Service) link(t *Task, run *Run) string {
	if s.cfg.PublicURL == "" {
		return ""
	}
	return fmt.Sprintf("%s/#/tasks/%d/runs/%d", strings.TrimRight(s.cfg.PublicURL, "/"), t.ID, run.ID)
}

// buildMessage 拼出任务结果的通知。标题以 “[SimpleOps” 开头（飞书、钉钉关键词）。
func (s *Service) buildMessage(t *Task, run *Run) notify.Message {
	scope := inventory.Scope{ProjectID: t.ProjectID, Environment: t.Environment}
	scopeName := t.ProjectID + " / " + t.Environment
	if p, err := s.inventory.Project(t.ProjectID); err == nil {
		if env, err := s.inventory.Environment(scope); err == nil {
			scopeName = p.Name + " / " + env.Name
		}
	}
	result := resultText(run)
	level := notify.LevelInfo
	switch {
	case run.Status == RunFailed:
		level = notify.LevelCritical
	case run.Verdict != VerdictNormal || run.Status == RunLimit:
		level = notify.LevelWarning
	}
	title := fmt.Sprintf("[SimpleOps 任务 #%d][%s] %s（%s）", t.ID, result, t.Name, scopeName)
	usage := fmt.Sprintf("用时 %s，%d 次查询，%d tokens", humanDuration(time.Duration(run.DurationMS)*time.Millisecond),
		run.ToolCalls, run.InputTokens+run.OutputTokens)
	body := run.Summary
	if run.Status == RunFailed {
		body = strings.TrimSpace("运行出错：" + run.Error + "\n\n" + run.Summary)
	}
	modeText := map[string]string{NotifyAlways: "每次都通知", NotifyAbnormal: "只在异常或失败时通知"}[t.NotifyMode]
	return notify.Message{
		Event: notify.EventTaskResult,
		Title: title,
		Level: level,
		Intro: fmt.Sprintf("SimpleOps 运行了任务「%s」（只读查询，没有做任何修改）。", t.Name),
		Fields: []notify.Field{
			{Name: "任务", Value: fmt.Sprintf("#%d %s", t.ID, t.Name)},
			{Name: "项目 / 环境", Value: scopeName},
			{Name: "触发", Value: run.TriggerDetail},
			{Name: "结果", Value: result},
			{Name: "用量", Value: usage},
		},
		BodyTitle: "结论",
		Body:      body,
		Link:      s.link(t, run),
		LinkText:  "打开这次运行",
		Footer:    fmt.Sprintf("这个任务设置为“%s”，可以在 SimpleOps 任务页修改。", modeText),
		Data: map[string]any{
			"task_id": t.ID, "task_name": t.Name, "run_id": run.ID, "status": run.Status, "verdict": run.Verdict,
			"trigger": run.Trigger, "project_id": t.ProjectID, "environment": t.Environment,
			"event_kind": run.EventKind, "event_ref": run.EventRef,
		},
	}
}

// humanDuration 把时长写成“2 分 10 秒”。
func humanDuration(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	m := int(d.Minutes())
	sec := int(d.Seconds()) - m*60
	if sec == 0 {
		return fmt.Sprintf("%d 分", m)
	}
	return fmt.Sprintf("%d 分 %d 秒", m, sec)
}
