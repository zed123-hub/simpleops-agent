package incident

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// Notice 是一次故障通知要用到的信息，由 buildMessage 按事件排成 notify.Message，再按环境的通知规则发出去。
type Notice struct {
	Scope           inventory.Scope
	ProjectName     string
	EnvironmentName string
	Location        *time.Location // 环境时区，时间按它显示
	Incident        Incident
	Alerts          []RelatedAlert         // 故障下的全部关联告警（最严重的在前）；只有一条时和 Incident 上的一样
	Sources         *evidence.SourceReport // 调查结论引用的来源（[E1] 等），通知里要列出来，方便核对
	Link            string                 // 故障页面地址（没配置 public_url 时为空）
	Round           int                    // 这条故障第几次调查（1 = 第一次；0 当作 1）
	Reason          string                 // 重新调查的原因（ReasonRefire / ReasonManual / ReasonEscalated），第一次为空
	From, Next      string                 // 级别升高的通知：原来的级别、接下来怎么办
	Skipped         string                 // 新故障的通知：为什么没有自动调查（为空就是会调查）
}

// scopeName 是“项目 / 环境”的显示名。
func (n Notice) scopeName() string {
	if n.ProjectName == "" {
		return n.Scope.String()
	}
	return strings.TrimSpace(n.ProjectName + " / " + n.EnvironmentName)
}

// loc 返回环境时区（没有时用本机时区）。
func (n Notice) loc() *time.Location {
	if n.Location == nil {
		return time.Local
	}
	return n.Location
}

// reasonText 是重新调查原因的中文。
var reasonText = map[string]string{ReasonRefire: "告警恢复后又发生", ReasonManual: "有人点了重新调查", ReasonEscalated: "归并进了级别更高的告警"}

// displayTitle 是通知里的故障标题：多条关联告警时后面加“等 N 条告警”。
func displayTitle(inc Incident) string {
	if inc.AlertCount > 1 {
		return fmt.Sprintf("%s 等 %d 条告警", inc.Title, inc.AlertCount)
	}
	return inc.Title
}

// objectText 是通知里“对象”的写法。对象本身是地址时（黑盒探测的 http://主机:端口/路径），去掉协议、账号和参数，
// 只留“主机:端口/路径”：看通知的人仍然知道是哪台机器、哪个接口，但它不再是能点开的链接。
func objectText(target string) string {
	u, err := url.Parse(strings.TrimSpace(target))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return target
	}
	return strings.TrimSuffix(u.Host+u.Path, "/")
}

// alertLine 是一条关联告警的一行说明：“DemoAppPortDown（严重，对象 x，正在发生，3 次）”。
func alertLine(a RelatedAlert) string {
	parts := []string{sevName(a.Severity)}
	if a.Target != "" {
		parts = append(parts, "对象 "+objectText(a.Target))
	}
	if a.AlertStatus == "resolved" {
		parts = append(parts, "已恢复")
	} else {
		parts = append(parts, "正在发生")
	}
	if a.FiredCount > 1 {
		parts = append(parts, fmt.Sprintf("%d 次", a.FiredCount))
	}
	line := fmt.Sprintf("%s（%s）", a.AlertName, strings.Join(parts, "，"))
	if a.Title != "" && a.Title != a.AlertName {
		line += "：" + a.Title
	}
	return line
}

// alertsSummary 是通知里“关联告警”一栏：多条时列出每一条，一条时为空（上面已经写了告警）。
func (n Notice) alertsSummary() string {
	if len(n.Alerts) < 2 {
		return ""
	}
	lines := make([]string, 0, len(n.Alerts))
	for _, a := range n.Alerts {
		lines = append(lines, alertLine(a))
	}
	return fmt.Sprintf("%d 条：", len(n.Alerts)) + strings.Join(lines, "；")
}

// label 是时间线、邮件里对这次调查的称呼：“自动调查”“第 2 次调查（告警恢复后又发生）”。
func (r investigationRun) label() string {
	if r.Round <= 1 {
		return "自动调查"
	}
	if why := reasonText[r.Reason]; why != "" {
		return fmt.Sprintf("第 %d 次调查（%s）", r.Round, why)
	}
	return fmt.Sprintf("第 %d 次调查", r.Round)
}

// sourceStatusText 是来源状态的中文。
var sourceStatusText = map[evidence.Status]string{
	evidence.StatusOK: "成功", evidence.StatusEmpty: "无数据", evidence.StatusError: "查询失败", evidence.StatusDenied: "被拒绝",
}

// sourceKindText 是通知里一条来源的种类、状态和查询时间：“Prometheus 指标，成功，12-10 15:04:05 查询”。
func sourceKindText(item evidence.Evidence, loc *time.Location) string {
	return fmt.Sprintf("%s，%s，%s 查询", evidence.KindText(item.Kind), sourceStatusText[item.Status], item.QueriedAt.In(loc).Format("01-02 15:04:05"))
}

// sourcesNote 写在通知的来源列表后面：查询内容和核对链接只在故障页面里有。
const sourcesNote = "查询内容和核对链接请在 SimpleOps 故障页面的“来源”里查看（通知里不带内部系统的地址）。"

// sourceLines 把来源排成纯文本，每条一行：编号、标题、种类、状态、查询时间。
// 不写查询内容和链接：通知会经过邮箱服务商和群聊平台，PromQL、命令、Grafana 地址会暴露内部主机和网络结构。
func sourceLines(report *evidence.SourceReport, loc *time.Location, siteLink string) []string {
	if report == nil {
		return nil
	}
	var lines []string
	if len(report.Items) == 0 && report.Unknown {
		lines = append(lines, "未知："+report.Note)
	}
	for _, s := range report.Skills {
		lines = append(lines, fmt.Sprintf("用到的技能：%s（%s）", s.Name, evidence.SkillHowText(s)))
	}
	for _, item := range report.Items {
		lines = append(lines, fmt.Sprintf("[%s] %s（%s）", item.ID, notify.StripLinks(item.Title, siteLink), sourceKindText(item, loc)))
	}
	if len(report.Items) > 0 {
		lines = append(lines, "", sourcesNote)
	}
	return lines
}

// buildQuestion 生成自动调查时交给 Agent 的问题（prompts/incident/investigation.tmpl）：告警的全部信息 + 调查要求。
// 重新调查时（run.Round > 1）同一个调查会话里已经有上次的问答，要求 Agent 重新查现在的状态再和上次对比，不能照抄上次的结论。
func buildQuestion(inc *Incident, alerts []RelatedAlert, run investigationRun, loc *time.Location) string {
	type alert struct {
		N                                  int
		Line, SourceID, Start, Description string
		Labels                             string
	}
	data := struct {
		Kind                                      string // grouped / new（第一次调查）、escalated / refire / manual（重新调查）
		AlertCount, Round, FiredCount             int
		ID                                        uint
		AlertName, Severity, SourceID             string
		Title, Description, Target, Start, Labels string  // Title 和告警名一样时为空
		Alerts                                    []alert // 只有一条告警时为空
	}{AlertCount: len(alerts), Round: run.Round, FiredCount: inc.FiredCount, ID: inc.ID,
		AlertName: inc.AlertName, Severity: inc.Severity, SourceID: inc.SourceID,
		Description: inc.Description, Target: inc.Target, Start: inc.FirstSeenAt.In(loc).Format("2006-01-02 15:04:05 MST")}
	switch {
	case run.Round <= 1 && len(alerts) > 1:
		data.Kind = "grouped"
	case run.Round <= 1:
		data.Kind = "new"
	case run.Reason == ReasonEscalated:
		data.Kind = "escalated"
	case run.Reason == ReasonRefire:
		data.Kind = "refire"
	default:
		data.Kind = "manual"
	}
	if inc.Title != inc.AlertName {
		data.Title = inc.Title
	}
	if len(inc.Labels) > 0 {
		data.Labels = formatMap(inc.Labels)
	}
	if len(alerts) > 1 {
		for i, a := range alerts {
			item := alert{N: i + 1, Line: alertLine(a), SourceID: a.SourceID, Start: a.FirstSeenAt.In(loc).Format("01-02 15:04:05")}
			if a.Description != "" && a.Description != a.Title {
				item.Description = truncate(a.Description, 300)
			}
			if len(a.Labels) > 0 {
				item.Labels = formatMap(a.Labels)
			}
			data.Alerts = append(data.Alerts, item)
		}
	}
	return prompts.Render("incident/investigation.tmpl", data)
}

// formatMap 把标签排序后写成 k=v, k=v。
func formatMap(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+m[k])
	}
	return strings.Join(parts, ", ")
}

// severityText 把级别翻译成中文。
var severityText = map[string]string{"critical": "严重", "warning": "警告", "info": "提示"}

// sevName 返回级别的中文（不认识的原样返回）。
func sevName(sev string) string {
	if v := severityText[sev]; v != "" {
		return v
	}
	return sev
}

// sevLevel 把告警级别换成卡片颜色用的级别。
func sevLevel(sev string) string {
	switch sev {
	case "critical":
		return notify.LevelCritical
	case "warning":
		return notify.LevelWarning
	}
	return notify.LevelInfo
}

// eventName 是时间线上对通知事件的称呼。
var eventName = map[string]string{notify.EventNew: "新故障", notify.EventInvestigated: "调查完成", notify.EventResolved: "已解决"}

// buildMessage 按事件生成通知内容：新故障（收到告警）、调查完成（带结论和来源）、已解决（带原因）。
// 群机器人看 Title / Fields / Body，邮件用 Email 里排好的版本（调查完成的邮件带完整来源）。
func buildMessage(event string, n Notice) notify.Message {
	inc := n.Incident
	loc := n.loc()
	m := notify.Message{Event: event, Link: n.Link, Route: fmt.Sprintf("#/incidents/%d", inc.ID), Level: sevLevel(inc.Severity), Data: incidentData(n)}
	switch event {
	case notify.EventNew:
		m.Title = fmt.Sprintf("[SimpleOps 故障 #%d · 新故障][%s] %s（%s）", inc.ID, sevName(inc.Severity), displayTitle(inc), n.scopeName())
		m.Intro = "SimpleOps 收到告警，会自动调查（只读查询，不做任何修改），调查完成后再通知。同一对象几分钟内的其他告警会归到这条故障下，不再单独通知。"
		if n.Skipped != "" {
			m.Intro = "SimpleOps 收到告警，没有自动调查：" + n.Skipped + "。"
		}
		if n.Reason == ReasonEscalated {
			m.Title = fmt.Sprintf("[SimpleOps 故障 #%d · 级别升高][%s] %s（%s）", inc.ID, sevName(inc.Severity), displayTitle(inc), n.scopeName())
			m.Intro = fmt.Sprintf("这条故障的级别升高了：%s → %s。%s。", sevName(n.From), sevName(inc.Severity), n.Next)
		}
		m.Fields = []notify.Field{
			{Name: "告警", Value: fmt.Sprintf("%s（%s，来源 %s）", inc.AlertName, sevName(inc.Severity), inc.SourceID)},
			{Name: "项目 / 环境", Value: n.scopeName()},
			{Name: "对象", Value: objectText(inc.Target)},
			{Name: "开始时间", Value: inc.FirstSeenAt.In(loc).Format("2006-01-02 15:04:05 MST")},
			{Name: "告警说明", Value: truncate(inc.Description, 300)},
		}
	case notify.EventResolved:
		m.Level = notify.LevelResolved
		m.Title = fmt.Sprintf("[SimpleOps 故障 #%d · 已解决] %s（%s）", inc.ID, displayTitle(inc), n.scopeName())
		m.Intro = fmt.Sprintf("%s 确认了原因，故障已解决。", inc.ResolvedBy)
		resolved := ""
		if inc.ResolvedAt != nil {
			resolved = inc.ResolvedAt.In(loc).Format("2006-01-02 15:04:05 MST")
		}
		m.Fields = []notify.Field{
			{Name: "告警", Value: fmt.Sprintf("%s（%s，来源 %s）", inc.AlertName, sevName(inc.Severity), inc.SourceID)},
			{Name: "项目 / 环境", Value: n.scopeName()},
			{Name: "对象", Value: objectText(inc.Target)},
			{Name: "开始时间", Value: inc.FirstSeenAt.In(loc).Format("2006-01-02 15:04:05 MST")},
			{Name: "解决时间", Value: resolved},
			{Name: "共触发", Value: fmt.Sprintf("%d 次", inc.FiredCount)},
			{Name: "关联告警", Value: truncate(n.alertsSummary(), 600)},
		}
		m.BodyTitle, m.Body = "故障原因", strings.TrimSpace(inc.RootCause)
	default: // 调查完成
		r := renderInvestigation(n)
		// 群聊标题不带“（项目 / 环境）”，环境写在下面的概要行里（邮件标题照旧带，收件箱里好分）。
		m.Title = strings.TrimSuffix(r.Subject, "（"+n.scopeName()+"）")
		m.Intro = r.Intro
		for _, row := range r.Rows {
			m.Fields = append(m.Fields, notify.Field{Name: row[0], Value: row[1]})
		}
		m.Meta = investigationMeta(n, r.Partial)
		m.Ref = fmt.Sprintf("故障 #%d", inc.ID)
		// 群里看不到来源列表，去掉 [E1] 这类引用标记（完整结论和来源在故障页面、邮件里）；
		// 群聊只发结论那一段（notify 包处理），通用 Webhook 拿到完整结论。
		m.BodyTitle, m.Body = "调查结论", strings.TrimSpace(evidenceMarks.ReplaceAllString(r.Conclusion, ""))
		m.Footer = "故障确认原因后，请在故障页面点“解决”并填写原因。"
		m.Email = &notify.Mail{Subject: r.Subject, Text: r.Text, HTML: r.HTML}
	}
	return m
}

// investigationMeta 是“调查完成”在群聊里的概要行：环境 · 告警 · 对象 · 开始时间（· 第几次调查），
// 阶段性结论时第二行说明到了什么上限。
func investigationMeta(n Notice, partial string) string {
	inc := n.Incident
	parts := []string{n.scopeName(), fmt.Sprintf("告警 %s（%s）", inc.AlertName, sevName(inc.Severity))}
	if obj := objectText(inc.Target); obj != "" {
		parts = append(parts, "对象 "+obj)
	}
	parts = append(parts, "开始 "+inc.FirstSeenAt.In(n.loc()).Format("01-02 15:04"))
	if run := (investigationRun{Round: n.Round, Reason: n.Reason}); run.Round > 1 {
		parts = append(parts, run.label())
	}
	meta := strings.Join(parts, " · ")
	if partial != "" {
		meta += "\n" + partial
	}
	return meta
}

// incidentData 是给通用 Webhook 的结构化内容。
func incidentData(n Notice) map[string]any {
	inc := n.Incident
	data := map[string]any{
		"id": inc.ID, "title": inc.Title, "alert_name": inc.AlertName, "severity": inc.Severity, "target": objectText(inc.Target),
		"source_id": inc.SourceID, "project_id": inc.ProjectID, "environment": inc.Environment,
		"project_name": n.ProjectName, "environment_name": n.EnvironmentName,
		"status": inc.Status, "alert_status": inc.AlertStatus, "investigation": inc.Investigation,
		"first_seen_at": inc.FirstSeenAt.UTC().Format(time.RFC3339), "fired_count": inc.FiredCount,
		"round": max(n.Round, 1), "link": n.Link, "alert_count": max(inc.AlertCount, 1),
	}
	if len(n.Alerts) > 0 {
		alerts := make([]map[string]any, 0, len(n.Alerts))
		for _, a := range n.Alerts {
			alerts = append(alerts, map[string]any{
				"alert_name": a.AlertName, "title": a.Title, "severity": a.Severity, "target": objectText(a.Target),
				"source_id": a.SourceID, "alert_status": a.AlertStatus, "fired_count": a.FiredCount,
				"first_seen_at": a.FirstSeenAt.UTC().Format(time.RFC3339),
			})
		}
		data["alerts"] = alerts
	}
	if inc.Summary != "" {
		data["summary"] = inc.Summary
	}
	if inc.Status == StatusResolved {
		data["root_cause"], data["resolved_by"] = inc.RootCause, inc.ResolvedBy
		if inc.ResolvedAt != nil {
			data["resolved_at"] = inc.ResolvedAt.UTC().Format(time.RFC3339)
		}
	}
	return data
}

// investigationText 是排好版的“调查完成”通知：邮件的标题、纯文本、HTML，以及群机器人要用的说明、字段和结论。
type investigationText struct {
	Subject, Text, HTML string
	Intro               string
	Rows                [][2]string
	Conclusion          string // 调查结论（Markdown，已去掉外部链接和开头的阶段性提示）
	Partial             string // 阶段性结论时的一句说明，例如“到达 token 上限，下面是阶段性结论”；否则为空
}

// renderInvestigation 排版“调查完成”的通知。
func renderInvestigation(n Notice) investigationText {
	inc := n.Incident
	loc := n.loc()
	scopeName := n.scopeName()
	sev := sevName(inc.Severity)
	// 标题最前面放故障编号，收件箱里一眼能对上故障页面的 #编号（页面搜索框也能按编号搜）。
	run := investigationRun{Round: n.Round, Reason: n.Reason}
	tag := fmt.Sprintf("SimpleOps 故障 #%d", inc.ID)
	switch {
	case run.Round > 1 && run.Reason == ReasonRefire:
		tag += " · 再次发生"
	case run.Round > 1 && run.Reason == ReasonEscalated:
		tag += " · 新增告警"
	case run.Round > 1:
		tag += " · 重新调查"
	}
	subject := fmt.Sprintf("[%s][%s] %s（%s）", tag, sev, displayTitle(inc), scopeName)

	// 阶段性答复开头那段引用提示换成一句短的，放在结论上面（群聊放进概要行）。
	partial, conclusion := notify.SplitPartial(inc.Summary)
	switch {
	case inc.Investigation == InvestigationFailed && conclusion == "":
		conclusion = "自动调查没有完成：" + agent.ErrorSummary(inc.InvestigationError) + "\n请打开故障页面查看已经查到的内容，或手动追问。"
	case inc.Investigation == InvestigationFailed:
		conclusion += "\n\n（自动调查中途出错：" + agent.ErrorSummary(inc.InvestigationError) + "）"
	case conclusion == "":
		conclusion = "（没有调查结论）"
	}
	// 结论里 Agent 写进去的 Grafana、Prometheus 等地址不发出去，只留文字。
	conclusion = notify.StripLinks(conclusion, n.Link)

	rows := [][2]string{
		{"故障", fmt.Sprintf("#%d %s", inc.ID, displayTitle(inc))},
		{"项目 / 环境", scopeName},
		{"告警", fmt.Sprintf("%s（%s，来源 %s）", inc.AlertName, sev, inc.SourceID)},
		{"对象", objectText(inc.Target)},
		{"开始时间", inc.FirstSeenAt.In(loc).Format("2006-01-02 15:04:05 MST")},
	}
	if summary := n.alertsSummary(); summary != "" {
		rows = append(rows, [2]string{"关联告警", summary})
	}
	intro := "SimpleOps 收到告警并做了自动调查（只读查询，没有做任何修改）。"
	if run.Round > 1 {
		rows = append(rows, [2]string{"本次调查", run.label() + "，上次的结论在故障页面的调查对话里"})
		intro = fmt.Sprintf("这是故障 #%d 的%s，SimpleOps 重新做了自动调查（只读查询，没有做任何修改）。", inc.ID, run.label())
	}
	if inc.Description != "" {
		rows = append(rows, [2]string{"告警说明", inc.Description})
	}

	var text strings.Builder
	text.WriteString(intro + "\n\n")
	for _, r := range rows {
		if r[1] != "" {
			fmt.Fprintf(&text, "%s：%s\n", r[0], r[1])
		}
	}
	if n.Link != "" {
		fmt.Fprintf(&text, "故障页面：%s\n", n.Link)
	}
	text.WriteString("\n======== 调查结论 ========\n\n")
	if partial != "" {
		text.WriteString("（" + partial + "）\n\n")
	}
	text.WriteString(conclusion)
	if lines := sourceLines(n.Sources, loc, n.Link); len(lines) > 0 {
		text.WriteString("\n\n======== 来源 ========\n\n")
		text.WriteString(strings.Join(lines, "\n"))
	}
	text.WriteString("\n\n——\n故障确认原因后，请在故障页面点“解决”并填写原因。\n")

	var h strings.Builder
	h.WriteString(`<div style="font-family:-apple-system,'PingFang SC','Microsoft YaHei',sans-serif;font-size:14px;color:#1f1e1c;max-width:760px">`)
	fmt.Fprintf(&h, `<p style="color:#75726a">%s</p>`, html.EscapeString(intro))
	h.WriteString(`<table cellpadding="6" style="border-collapse:collapse;border:1px solid #e3dfd3;margin-bottom:12px">`)
	for _, r := range rows {
		if r[1] != "" {
			fmt.Fprintf(&h, `<tr><td style="background:#f3f1ea;white-space:nowrap">%s</td><td>%s</td></tr>`,
				html.EscapeString(r[0]), html.EscapeString(r[1]))
		}
	}
	h.WriteString(`</table>`)
	if n.Link != "" {
		fmt.Fprintf(&h, `<p><a href="%s" style="color:#c96442">打开故障页面</a>（可以继续追问、查看来源、填写原因后解决）</p>`, html.EscapeString(n.Link))
	}
	h.WriteString(`<h3 style="margin:16px 0 8px">调查结论</h3>`)
	if partial != "" {
		fmt.Fprintf(&h, `<p style="margin:0 0 8px;padding:6px 10px;background:#fbf3e4;border-radius:6px;color:#8a5a12">%s</p>`,
			html.EscapeString(partial))
	}
	fmt.Fprintf(&h, `<div style="line-height:1.7;border-left:3px solid #c96442;padding-left:12px">%s</div>`,
		notify.MarkdownToHTML(conclusion))
	writeSourcesHTML(&h, n.Sources, loc, n.Link)
	h.WriteString(`<p style="color:#75726a;margin-top:16px">故障确认原因后，请在故障页面点“解决”并填写原因。</p></div>`)
	return investigationText{Subject: subject, Text: text.String(), HTML: h.String(), Intro: intro, Rows: rows,
		Conclusion: conclusion, Partial: partial}
}

// writeSourcesHTML 把来源排成 HTML 列表：编号、标题、种类、状态、查询时间。和 sourceLines 一样不带查询内容和链接。
func writeSourcesHTML(h *strings.Builder, report *evidence.SourceReport, loc *time.Location, siteLink string) {
	if report == nil {
		return
	}
	if len(report.Skills) > 0 {
		names := make([]string, 0, len(report.Skills))
		for _, s := range report.Skills {
			names = append(names, html.EscapeString(fmt.Sprintf("%s（%s）", s.Name, evidence.SkillHowText(s))))
		}
		fmt.Fprintf(h, `<p style="margin:16px 0 0;color:#75726a">用到的技能：%s</p>`, strings.Join(names, "、"))
	}
	if len(report.Items) == 0 {
		if report.Unknown {
			fmt.Fprintf(h, `<h3 style="margin:16px 0 8px">来源</h3><p style="color:#a46a12">未知：%s</p>`, html.EscapeString(report.Note))
		}
		return
	}
	h.WriteString(`<h3 style="margin:16px 0 8px">来源</h3><ol style="padding-left:20px;margin:0;line-height:1.6">`)
	for _, item := range report.Items {
		fmt.Fprintf(h, `<li style="margin-bottom:6px"><b>[%s]</b> %s <span style="color:#75726a">（%s）</span></li>`,
			html.EscapeString(item.ID), html.EscapeString(notify.StripLinks(item.Title, siteLink)), html.EscapeString(sourceKindText(item, loc)))
	}
	fmt.Fprintf(h, `</ol><p style="color:#75726a;font-size:12.5px;margin:8px 0 0">%s</p>`, html.EscapeString(sourcesNote))
}

// evidenceMarks 匹配答复里的 [E1] 这类引用标记。写进知识库草稿时去掉：草稿里没有当时的证据列表。
var evidenceMarks = regexp.MustCompile(`\s?\[E\d+\]`)

// buildDraft 按模板生成知识库复盘草稿（Markdown），运维审核时补充处理过程和预防措施。
func buildDraft(inc *Incident, loc *time.Location, link string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# 故障复盘：%s\n\n", inc.Title)
	b.WriteString("> 由故障解决时自动生成的草稿：请核对、补充“处理过程”和“预防措施”后再审核发布。")
	if link != "" {
		fmt.Fprintf(&b, "原始故障：%s", link)
	} else {
		fmt.Fprintf(&b, "原始故障：#%d", inc.ID)
	}
	b.WriteString("\n\n## 现象\n\n")
	fmt.Fprintf(&b, "- 告警：%s（级别 %s，来源 %s）\n", inc.AlertName, inc.Severity, inc.SourceID)
	if inc.Target != "" {
		fmt.Fprintf(&b, "- 对象：%s\n", inc.Target)
	}
	fmt.Fprintf(&b, "- 环境：%s/%s\n", inc.ProjectID, inc.Environment)
	fmt.Fprintf(&b, "- 首次发生：%s，共触发 %d 次\n", inc.FirstSeenAt.In(loc).Format("2006-01-02 15:04 MST"), inc.FiredCount)
	if inc.Description != "" {
		fmt.Fprintf(&b, "- 告警说明：%s\n", inc.Description)
	}
	b.WriteString("\n## 根因\n\n")
	b.WriteString(strings.TrimSpace(inc.RootCause))
	if inc.ResolvedBy != "" {
		fmt.Fprintf(&b, "\n\n（%s 确认）", inc.ResolvedBy)
	}
	if summary := strings.TrimSpace(evidenceMarks.ReplaceAllString(inc.Summary, "")); summary != "" {
		b.WriteString("\n\n## 调查结论（Agent 自动调查，供参考）\n\n")
		b.WriteString(summary)
	}
	b.WriteString("\n\n## 处理过程\n\n（请补充：做了哪些操作、怎么确认恢复的）\n\n## 预防措施\n\n（请补充）\n")
	return b.String()
}
