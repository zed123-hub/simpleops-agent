package task

import (
	"context"
	"fmt"
	"html"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
)

// 本文件是任务结果的通知：按任务的“什么时候通知”决定发不发，发到任务自己勾选的通知方式（NotifyTargets）。
// 和故障通知分开：故障按环境的通知规则发，任务不再看那些规则（docs/design/30-任务通知与网页提醒.md）。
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

// notifyRun 按“什么时候通知”和任务勾选的通知方式发通知，结果记在运行记录上。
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
	if len(t.NotifyTargets) == 0 {
		s.saveNotify(ctx, run, nil, "这个任务没有勾选通知方式（在任务的编辑页“通知”里勾选），没有发送")
		return
	}
	scope := inventory.Scope{ProjectID: t.ProjectID, Environment: t.Environment}
	sendCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	link := s.link(t, run)
	if sw, ok := s.notifier.(LinkSwitch); ok && !sw.IncludeLink(ctx) {
		link = "" // “设定 › 通知”里没打开“通知里带 SimpleOps 链接”（默认不带）
	}
	message := s.buildMessage(t, run, link)
	deliveries := s.notifier.DispatchTo(sendCtx, scope.ProjectID, scope.Environment, t.NotifyTargets, message)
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

// RemindAsker 在网页提醒里告诉提问的人：任务运行页里他追问的答完了，或者有询问卡片在等他回答（chat.SetUnseenHook，他不在页面上时才来）。
func (s *Service) RemindAsker(ctx context.Context, u chat.Unseen) {
	if s.notifier == nil {
		return
	}
	var run Run
	err := s.db.WithContext(ctx).Where("conversation_id = ?", u.ConversationID).Order("id DESC").First(&run).Error
	if err == nil {
		var t *Task
		if t, err = s.Get(ctx, run.TaskID); err == nil {
			_, err = s.notifier.Remind(ctx, t.ProjectID, t.Environment, u.User, notify.Followup{
				Subject: fmt.Sprintf("任务 #%d", t.ID), Name: cutName(t.Name, 60), Route: fmt.Sprintf("#/tasks/%d/runs/%d", t.ID, run.ID),
				Question: u.Question, Answer: u.Answer, Error: agent.ErrorSummary(u.Error),
			}.Message())
		}
	}
	if err != nil {
		log.Printf("会话 #%d 的追问答完了，网页提醒没留成：%v", u.ConversationID, err)
	}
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

// shortResult 是标题里的结果，例如“异常”“失败”“正常（阶段性）”。
func shortResult(run *Run) string {
	verdict := map[string]string{VerdictNormal: "正常", VerdictAbnormal: "异常", VerdictUnknown: "无法判断"}[run.Verdict]
	switch run.Status {
	case RunFailed:
		return "失败"
	case RunLimit:
		return verdict + "（阶段性）"
	}
	return verdict
}

// triggerShort 是概要行里的触发方式（和任务页“运行记录”的叫法一样）。
var triggerShort = map[string]string{
	RunSchedule: "定时", RunCatchup: "补跑", RunOnce: "一次性", RunManual: "手动运行", RunTrial: "试跑", RunEvent: "事件触发",
}

// buildMessage 拼出任务结果的通知。标题以 “[SimpleOps” 开头（飞书、钉钉关键词）。
//
// 群聊和邮件分开排（“群里只发结论，表格看邮件和页面”）：
//   - 群聊：短标题“[SimpleOps 任务 #2] 异常 · 任务名”，下面一行灰色概要（Meta：环境、触发、查询次数、用时、token），
//     正文只发结论那一段（notify 包按 Ref 提示完整结果在哪里看）；
//   - 邮件：HTML，字段排成表，结论里的表格画成真正的表格，不截断；
//   - 通用 Webhook 照旧拿到 Intro、Fields、完整正文和结构化的 task 字段。
//
// link 是这次运行的页面地址（不带链接时为空，邮件里也就不放）。
func (s *Service) buildMessage(t *Task, run *Run, link string) notify.Message {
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
	name := cutName(t.Name, 60)
	title := fmt.Sprintf("[SimpleOps 任务 #%d] %s · %s", t.ID, shortResult(run), name)
	duration := humanDuration(time.Duration(run.DurationMS) * time.Millisecond)
	tokens := run.InputTokens + run.OutputTokens
	usage := fmt.Sprintf("用时 %s，%d 次查询，%s token", duration, run.ToolCalls, thousands(tokens))

	// 阶段性答复开头那段引用提示换成一句短的，放进概要行和邮件的结论上面。
	partial, body := notify.SplitPartial(run.Summary)
	if partial == "" && run.Status == RunLimit {
		partial = "到达运行上限，下面是阶段性结论"
	}
	if run.Status == RunFailed {
		body = strings.TrimSpace("运行出错：" + agent.ErrorSummary(run.Error) + "\n\n" + body)
	}

	// 概要行：环境 · 触发 · 查询次数 · 用时 · token
	meta := []string{scopeName}
	if v := triggerShort[run.Trigger]; v != "" {
		meta = append(meta, v)
	}
	meta = append(meta, fmt.Sprintf("%d 次查询", run.ToolCalls), "用时 "+duration, thousands(tokens)+" token")
	metaText := strings.Join(meta, " · ")
	if partial != "" {
		metaText += "\n" + partial
	}

	modeText := map[string]string{NotifyAlways: "每次都通知", NotifyAbnormal: "只在异常或失败时通知"}[t.NotifyMode]
	footer := fmt.Sprintf("这个任务设置为“%s”，可以在 SimpleOps 任务页修改。", modeText)
	intro := fmt.Sprintf("SimpleOps 运行了任务「%s」（只读查询，没有做任何修改）。", t.Name)
	fields := []notify.Field{
		{Name: "任务", Value: fmt.Sprintf("#%d %s", t.ID, t.Name)},
		{Name: "项目 / 环境", Value: scopeName},
		{Name: "触发", Value: run.TriggerDetail},
		{Name: "结果", Value: result},
		{Name: "用量", Value: usage},
	}
	subject := fmt.Sprintf("[SimpleOps 任务 #%d] %s · %s（%s）", t.ID, shortResult(run), name, scopeName)
	return notify.Message{
		Event:     notify.EventTaskResult,
		Title:     title,
		Level:     level,
		Intro:     intro,
		Fields:    fields,
		Meta:      metaText,
		Ref:       fmt.Sprintf("任务 #%d · 运行 #%d", t.ID, run.ID),
		BodyTitle: "结论",
		Body:      body,
		Link:      link,
		LinkText:  "打开这次运行",
		Route:     fmt.Sprintf("#/tasks/%d/runs/%d", t.ID, run.ID),
		Footer:    footer,
		Email:     taskMail(subject, intro, fields, link, partial, body, footer),
		Data: map[string]any{
			"task_id": t.ID, "task_name": t.Name, "run_id": run.ID, "status": run.Status, "verdict": run.Verdict,
			"trigger": run.Trigger, "project_id": t.ProjectID, "environment": t.Environment,
			"event_kind": run.EventKind, "event_ref": run.EventRef,
		},
	}
}

// taskMail 排版任务结果的邮件：纯文本和 HTML 两份，内容一样（字段、链接、阶段性提示、完整结论、页脚）。
// 结论不截断，里面的表格在 HTML 里画成表格；去掉第一行的【正常】【异常】（字段里已经有“结果”）。
func taskMail(subject, intro string, fields []notify.Field, link, partial, body, footer string) *notify.Mail {
	conclusion := notify.CleanBody(body)
	if conclusion == "" {
		conclusion = "（没有结论）"
	}

	var text strings.Builder
	text.WriteString(intro + "\n\n")
	for _, f := range fields {
		if f.Value != "" {
			fmt.Fprintf(&text, "%s：%s\n", f.Name, f.Value)
		}
	}
	if link != "" {
		fmt.Fprintf(&text, "打开这次运行：%s\n", link)
	}
	text.WriteString("\n======== 结论 ========\n\n")
	if partial != "" {
		text.WriteString("（" + partial + "）\n\n")
	}
	text.WriteString(conclusion)
	text.WriteString("\n\n——\n" + footer + "\n")

	var h strings.Builder
	h.WriteString(`<div style="font-family:-apple-system,'PingFang SC','Microsoft YaHei',sans-serif;font-size:14px;color:#1f1e1c;max-width:760px">`)
	fmt.Fprintf(&h, `<p style="color:#75726a">%s</p>`, html.EscapeString(intro))
	h.WriteString(`<table cellpadding="6" style="border-collapse:collapse;border:1px solid #e3dfd3;margin-bottom:12px">`)
	for _, f := range fields {
		if f.Value != "" {
			fmt.Fprintf(&h, `<tr><td style="background:#f3f1ea;white-space:nowrap">%s</td><td>%s</td></tr>`,
				html.EscapeString(f.Name), html.EscapeString(f.Value))
		}
	}
	h.WriteString(`</table>`)
	if link != "" {
		fmt.Fprintf(&h, `<p><a href="%s" style="color:#c96442">打开这次运行</a>（查看每一步查了什么、接着追问）</p>`, html.EscapeString(link))
	}
	h.WriteString(`<h3 style="margin:16px 0 8px">结论</h3>`)
	if partial != "" {
		fmt.Fprintf(&h, `<p style="margin:0 0 8px;padding:6px 10px;background:#fbf3e4;border-radius:6px;color:#8a5a12">%s</p>`,
			html.EscapeString(partial))
	}
	fmt.Fprintf(&h, `<div style="line-height:1.7;border-left:3px solid #c96442;padding-left:12px">%s</div>`,
		notify.MarkdownToHTML(conclusion))
	fmt.Fprintf(&h, `<p style="color:#75726a;margin-top:16px">%s</p></div>`, html.EscapeString(footer))
	return &notify.Mail{Subject: subject, Text: text.String(), HTML: h.String()}
}

// cutName 把太长的任务名截到 n 个字（标题里用，完整名字在邮件的“任务”一栏和任务页）。
func cutName(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

// thousands 把数字写成带千分位的样子，例如 66724 → “66,724”。
func thousands(n int) string {
	s := strconv.Itoa(n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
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
