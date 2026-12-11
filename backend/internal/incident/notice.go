package incident

import (
	"bytes"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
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
	Reason          string                 // 重新调查的原因（ReasonRefire / ReasonManual），第一次为空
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

// buildQuestion 生成自动调查时交给 Agent 的问题：告警的全部信息 + 调查要求。
// 重新调查时（run.Round > 1）同一个调查会话里已经有上次的问答，要求 Agent 重新查现在的状态再和上次对比，不能照抄上次的结论。
func buildQuestion(inc *Incident, alerts []RelatedAlert, run investigationRun, loc *time.Location) string {
	var b strings.Builder
	switch {
	case run.Round <= 1 && len(alerts) > 1:
		fmt.Fprintf(&b, "【告警自动调查】刚收到 %d 条告警，按规则归在同一条故障下（同一对象、前后几分钟内），可能是同一个原因，请一起调查。\n\n", len(alerts))
	case run.Round <= 1:
		b.WriteString("【告警自动调查】刚收到一条告警，请调查。\n\n")
	case run.Reason == ReasonEscalated:
		fmt.Fprintf(&b, "【告警自动调查 · 第 %d 次】这条故障之前调查过（见上面的对话），之后又归并进了级别更高的告警（见下面的告警列表）。"+
			"请重新查现在的情况，不要直接沿用上次的结论；查完和上次对比，说明新告警和原来的是不是同一个原因。\n\n", run.Round)
	case run.Reason == ReasonRefire:
		fmt.Fprintf(&b, "【告警自动调查 · 第 %d 次】这条告警之前调查过（见上面的对话），之后告警恢复，现在又发生了（累计报了 %d 次）。"+
			"请重新查现在的情况，不要直接沿用上次的结论；查完和上次对比，指出哪些变了、哪些没变，是不是同一个原因。\n\n", run.Round, inc.FiredCount)
	default:
		fmt.Fprintf(&b, "【告警自动调查 · 第 %d 次】这条告警之前调查过（见上面的对话），现在要求重新调查。"+
			"请重新查现在的情况，不要直接沿用上次的结论；查完和上次对比，指出哪些变了、哪些没变。\n\n", run.Round)
	}
	fmt.Fprintf(&b, "- 故障编号：#%d\n", inc.ID)
	fmt.Fprintf(&b, "- 告警：%s（级别 %s，来源 %s）\n", inc.AlertName, inc.Severity, inc.SourceID)
	if inc.Title != inc.AlertName {
		fmt.Fprintf(&b, "- 说明：%s\n", inc.Title)
	}
	if inc.Description != "" {
		fmt.Fprintf(&b, "- 详细：%s\n", inc.Description)
	}
	if inc.Target != "" {
		fmt.Fprintf(&b, "- 对象：%s\n", inc.Target)
	}
	fmt.Fprintf(&b, "- 开始时间：%s\n", inc.FirstSeenAt.In(loc).Format("2006-01-02 15:04:05 MST"))
	if len(inc.Labels) > 0 {
		b.WriteString("- 标签：" + formatMap(inc.Labels) + "\n")
	}
	if len(alerts) > 1 {
		fmt.Fprintf(&b, "\n这条故障下的全部 %d 条告警（归并规则只是按对象和时间猜的，也可能不是同一个原因，请核实）：\n", len(alerts))
		for i, a := range alerts {
			fmt.Fprintf(&b, "%d. %s，来源 %s，开始 %s", i+1, alertLine(a), a.SourceID, a.FirstSeenAt.In(loc).Format("01-02 15:04:05"))
			if a.Description != "" && a.Description != a.Title {
				b.WriteString("；详细：" + truncate(a.Description, 300))
			}
			if len(a.Labels) > 0 {
				b.WriteString("；标签：" + formatMap(a.Labels))
			}
			b.WriteString("\n")
		}
	}
	b.WriteString(`
请按下面的顺序调查，只依据查到的证据下结论：
1. 先确认告警现在是否仍然存在、当前数值是多少；
2. 找出最可能的原因（可以看指标趋势、相关主机和 Kubernetes 的状态、日志）；有多条告警时说明它们是不是同一个原因；
3. 说明影响范围；
4. 给出建议的处理步骤（你只有只读权限，需要执行的命令写成建议，由人来执行）。
答复最前面用一两句话写结论。查不到的写“未能确认”，并说明还需要查什么。`)
	return b.String()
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
	m := notify.Message{Event: event, Link: n.Link, Level: sevLevel(inc.Severity), Data: incidentData(n)}
	switch event {
	case notify.EventNew:
		m.Title = fmt.Sprintf("[SimpleOps 故障 #%d · 新故障][%s] %s（%s）", inc.ID, sevName(inc.Severity), displayTitle(inc), n.scopeName())
		m.Intro = "SimpleOps 收到告警，会自动调查（只读查询，不做任何修改），调查完成后再通知。同一对象几分钟内的其他告警会归到这条故障下，不再单独通知。"
		if inc.Investigation == InvestigationSkipped {
			m.Intro = "SimpleOps 收到告警。这个告警来源设置为不自动调查，需要时可以在故障页面点“开始调查”。"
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
		subject, text, htmlBody, intro, rows, conclusion := renderInvestigation(n)
		m.Title, m.Intro = subject, intro
		for _, r := range rows {
			m.Fields = append(m.Fields, notify.Field{Name: r[0], Value: r[1]})
		}
		// 群里看不到来源列表，去掉 [E1] 这类引用标记（完整结论和来源在故障页面、邮件里）。
		m.BodyTitle, m.Body = "调查结论", strings.TrimSpace(evidenceMarks.ReplaceAllString(conclusion, ""))
		m.Footer = "故障确认原因后，请在故障页面点“解决”并填写原因。"
		m.Email = &notify.Mail{Subject: subject, Text: text, HTML: htmlBody}
	}
	return m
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

// renderInvestigation 排版“调查完成”的通知：邮件的标题、纯文本、HTML，以及群机器人要用的说明、字段和结论。
func renderInvestigation(n Notice) (subject, textBody, htmlBody, intro string, rows [][2]string, conclusion string) {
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
	subject = fmt.Sprintf("[%s][%s] %s（%s）", tag, sev, displayTitle(inc), scopeName)

	conclusion = strings.TrimSpace(inc.Summary)
	switch {
	case inc.Investigation == InvestigationFailed && conclusion == "":
		conclusion = "自动调查没有完成：" + inc.InvestigationError + "\n请打开故障页面查看已经查到的内容，或手动追问。"
	case inc.Investigation == InvestigationFailed:
		conclusion += "\n\n（自动调查中途出错：" + inc.InvestigationError + "）"
	case conclusion == "":
		conclusion = "（没有调查结论）"
	}
	// 结论里 Agent 写进去的 Grafana、Prometheus 等地址不发出去，只留文字。
	conclusion = notify.StripLinks(conclusion, n.Link)

	rows = [][2]string{
		{"故障", fmt.Sprintf("#%d %s", inc.ID, displayTitle(inc))},
		{"项目 / 环境", scopeName},
		{"告警", fmt.Sprintf("%s（%s，来源 %s）", inc.AlertName, sev, inc.SourceID)},
		{"对象", objectText(inc.Target)},
		{"开始时间", inc.FirstSeenAt.In(loc).Format("2006-01-02 15:04:05 MST")},
	}
	if summary := n.alertsSummary(); summary != "" {
		rows = append(rows, [2]string{"关联告警", summary})
	}
	intro = "SimpleOps 收到告警并做了自动调查（只读查询，没有做任何修改）。"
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
	fmt.Fprintf(&h, `<div style="line-height:1.7;border-left:3px solid #c96442;padding-left:12px">%s</div>`,
		markdownToHTML(conclusion))
	writeSourcesHTML(&h, n.Sources, loc, n.Link)
	h.WriteString(`<p style="color:#75726a;margin-top:16px">故障确认原因后，请在故障页面点“解决”并填写原因。</p></div>`)
	return subject, text.String(), h.String(), intro, rows, conclusion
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

// emailMarkdown 把调查结论（Markdown）转成 HTML。不开启 unsafe：结论里夹带的原始 HTML 不会原样输出。
var emailMarkdown = goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough))

// emailStyles 给常见标签加上内联样式。邮件客户端大多不认 <style>，只能写在标签上。
var emailStyles = strings.NewReplacer(
	"<pre>", `<pre style="background:#f1eee6;padding:8px 10px;border-radius:6px;overflow-x:auto;font-size:12.5px;line-height:1.5">`,
	"<code>", `<code style="background:#f1eee6;padding:1px 4px;border-radius:4px;font-size:12.5px">`,
	"<table>", `<table cellpadding="5" style="border-collapse:collapse;font-size:13px">`,
	"<th>", `<th style="border:1px solid #e3dfd3;background:#f3f1ea;text-align:left">`,
	"<td>", `<td style="border:1px solid #e3dfd3">`,
	"<blockquote>", `<blockquote style="margin:8px 0;padding:2px 12px;border-left:3px solid #cfcabb;color:#75726a">`,
)

// markdownToHTML 转换失败时退回纯文本（保留换行）。
func markdownToHTML(md string) string {
	var buf bytes.Buffer
	if err := emailMarkdown.Convert([]byte(md), &buf); err != nil {
		return `<div style="white-space:pre-wrap">` + html.EscapeString(md) + `</div>`
	}
	return emailStyles.Replace(buf.String())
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
