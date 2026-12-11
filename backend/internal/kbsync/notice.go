package kbsync

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
)

// 本文件是同步结果的通知：按来源的通知方式（默认只在失败时）决定发不发，按环境的“任务结果”通知规则决定发到哪里。
// 通知里不写仓库地址（内部系统的地址不进通知，见 notify/links.go），只写来源名称、分支、目录和提交号。

// shouldNotify 判断这次同步要不要通知：“只在失败时”包括整次失败和有文件失败。
func shouldNotify(mode string, run *Run) bool {
	switch mode {
	case NotifyAlways:
		return true
	case NotifyFailure:
		return run.Status == RunFailed || run.Status == RunPartial
	}
	return false
}

// statusText 是同步结果的说法。
func statusText(status string) string {
	switch status {
	case RunDone:
		return "成功"
	case RunPartial:
		return "部分失败"
	case RunFailed:
		return "失败"
	}
	return status
}

// notifyRun 按通知方式发通知，结果记在同步记录上。
func (s *Service) notifyRun(ctx context.Context, src *Source, run *Run) {
	result := ""
	switch {
	case !shouldNotify(src.NotifyMode, run):
		if src.NotifyMode == NotifyNone {
			result = "来源设为不通知"
		} else {
			result = "同步成功，按“只在失败时通知”没有发送"
		}
	case s.notifier == nil:
		result = "没有配置通知，没有发送"
	default:
		env := src.Environment
		if env == "" {
			env = src.NotifyEnvironment
		}
		if env == "" {
			result = "通用库的来源没有选“按哪个环境的通知规则发”，没有发送"
			break
		}
		sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		deliveries := s.notifier.Dispatch(sendCtx, src.ProjectID, env, s.buildMessage(src, run, env))
		cancel()
		if len(deliveries) == 0 {
			result = "环境 " + env + " 没有设置“任务结果”的通知规则（资源管理 › 环境 › 通知规则），没有发送"
			break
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
		result = strings.Join(parts, "。")
	}
	run.NotifyResult = result
	s.db.WithContext(context.WithoutCancel(ctx)).Model(run).Update("notify_result", result)
}

// buildMessage 拼出通知。标题以 “[SimpleOps” 开头（飞书、钉钉关键词）。
func (s *Service) buildMessage(src *Source, run *Run, env string) notify.Message {
	scopeName := src.ProjectID + " / " + env
	if p, err := s.inv.Project(src.ProjectID); err == nil {
		scopeName = p.Name
		if e, err := s.inv.Environment(inventory.Scope{ProjectID: src.ProjectID, Environment: env}); err == nil {
			scopeName += " / " + e.Name
		}
	}
	status := statusText(run.Status)
	level := notify.LevelInfo
	switch run.Status {
	case RunFailed:
		level = notify.LevelCritical
	case RunPartial:
		level = notify.LevelWarning
	}
	where := src.Branch
	if src.Path != "" {
		where += " · " + src.Path
	}
	commit := "—"
	if run.CommitSHA != "" {
		commit = shortCommit(run.CommitSHA)
	}
	var body strings.Builder
	if run.Error != "" {
		body.WriteString("同步出错：" + run.Error + "\n\n")
	}
	shown := 0
	for _, it := range run.Items {
		if it.Action != ActionFailed {
			continue
		}
		if shown == 0 {
			body.WriteString("没导入成功的文件（下次同步会重试）：\n")
		}
		if shown < 10 {
			fmt.Fprintf(&body, "- %s：%s\n", it.Path, it.Reason)
		}
		shown++
	}
	if shown > 10 {
		fmt.Fprintf(&body, "- ……共 %d 个\n", shown)
	}
	if body.Len() == 0 {
		body.WriteString(run.Summary())
	}
	link := ""
	if s.cfg.PublicURL != "" {
		link = strings.TrimRight(s.cfg.PublicURL, "/") + "/#/knowledge"
	}
	modeText := map[string]string{NotifyAlways: "每次同步都通知", NotifyFailure: "只在失败时通知"}[src.NotifyMode]
	return notify.Message{
		Event: notify.EventTaskResult,
		Title: fmt.Sprintf("[SimpleOps 知识库同步][%s] %s（%s）", status, src.Name, scopeName),
		Level: level,
		Intro: fmt.Sprintf("SimpleOps 从 Git 同步了知识库文件夹「%s」（只读取仓库，不会改仓库）。", src.FolderName),
		Fields: []notify.Field{
			{Name: "来源", Value: src.Name},
			{Name: "知识库", Value: src.libraryText() + " › " + src.FolderName},
			{Name: "分支 / 目录", Value: where},
			{Name: "提交", Value: commit},
			{Name: "结果", Value: status + "：" + run.Summary()},
			{Name: "触发", Value: triggerText(run)},
		},
		BodyTitle: "详情",
		Body:      strings.TrimSpace(body.String()),
		Link:      link,
		LinkText:  "打开知识库",
		Footer:    fmt.Sprintf("这个来源设置为“%s”，可以在 SimpleOps 知识库的文件夹菜单 › 同步设置里修改。", modeText),
		Data: map[string]any{
			"kind": "kb_sync", "source_id": src.ID, "source_name": src.Name, "run_id": run.ID, "status": run.Status,
			"trigger": run.Trigger, "project_id": src.ProjectID, "environment": src.Environment, "commit": run.CommitSHA,
			"created": run.CreatedCount, "updated": run.UpdatedCount, "deleted": run.DeletedCount, "failed": run.FailedCount,
		},
	}
}

// triggerText 是触发方式的说法。
func triggerText(run *Run) string {
	switch run.Trigger {
	case TriggerSchedule:
		return "定时同步"
	case TriggerCatchup:
		return "补跑（服务停机错过了定时）"
	case TriggerManual:
		if run.TriggeredBy != "" {
			return "手动（" + run.TriggeredBy + "）"
		}
		return "手动"
	}
	return run.Trigger
}

// shortCommit 取提交号前 8 位。
func shortCommit(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
