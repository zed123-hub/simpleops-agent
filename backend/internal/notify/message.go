package notify

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// 通知事件：故障的通知按每个环境的规则、按事件决定发不发、发给谁；任务结果按任务自己勾选的通知方式发。
const (
	EventNew          = "incident_new" // 新故障：收到告警、建了故障记录（自动调查刚开始）
	EventInvestigated = "investigated" // 调查完成：带调查结论（新故障自动调查、告警恢复后又发生时自动重新调查）
	// EventInvestigatedManual 是有人在故障页面点“调查 / 重新调查”以后调查完成。消息内容和“调查完成”一样，
	// 只是单独一个规则选项：点的人就在页面上看着结果，默认不必再往群里发（新建规则时不勾）。
	EventInvestigatedManual = "investigated_manual"
	EventResolved           = "resolved" // 已解决：有人确认原因并解决
	// EventTaskResult 是任务结果：任务运行完，按任务的“什么时候通知”决定发不发，发到任务自己勾选的通知方式
	// （不再走环境的通知规则，见 docs/design/30-任务通知与网页提醒.md）。
	EventTaskResult = "task_result"
	// EventAnswered、EventAsking 只出现在网页提醒里（Remind）：故障、任务运行页里的追问答完了、询问卡片在等人回答，
	// 而提问的人不在页面上。
	EventAnswered = "answered"
	EventAsking   = "asking"
	EventTest     = "test" // 页面上点“发测试消息”
)

// Events 是环境的通知规则里可以选的事件（都是故障的事件），顺序就是页面上的顺序。
// 任务结果不在这里：每个任务在自己的编辑页里选通知方式（Target）。
var Events = []struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}{
	{EventNew, "新故障"},
	{EventInvestigated, "调查完成"},
	{EventInvestigatedManual, "手动调查完成"},
	{EventResolved, "已解决"},
}

// validEvent 判断是不是规则里能选的事件。
func validEvent(e string) bool {
	for _, x := range Events {
		if x.ID == e {
			return true
		}
	}
	return false
}

// 卡片颜色用的级别。
const (
	LevelCritical = "critical"
	LevelWarning  = "warning"
	LevelInfo     = "info"
	LevelResolved = "resolved"
)

// Field 是通知里的一行“名称：内容”（故障、环境、对象、开始时间……）。
type Field struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Message 是一条要发出去的通知。故障模块填好内容，各渠道按自己的格式排版：
// 群机器人发卡片或 Markdown（正文太长时截断，完整内容在故障页面），邮件用 Email 里排好的版本。
type Message struct {
	Event string
	// RuleEvent 是按哪种事件挑规则，为空时就是 Event。手动调查完成时 Event 照旧是“调查完成”（消息内容、
	// Webhook 里的 event 都不变，接收方不用改），只发给勾了“手动调查完成”的规则。
	RuleEvent string
	// Title 是一行标题，最前面总是 “[SimpleOps …]”：钉钉、飞书安全设置选“自定义关键词”时填 SimpleOps 就能收到。
	Title  string
	Level  string // critical / warning / info / resolved，决定卡片颜色
	Intro  string // 一句话说明，例如“SimpleOps 收到告警，正在自动调查（只读）。”
	Fields []Field
	// Meta 是群聊里代替“说明 + 字段”的一两行概要（灰色小字），例如“演示项目 / 实验环境 · 一次性 · 7 次查询 · 用时 7 分 54 秒”。
	// 为空时群聊照旧显示 Intro 和 Fields。通用 Webhook、纯文本邮件始终用 Intro 和 Fields。
	Meta string
	// Ref 是在 SimpleOps 里怎么找到它，例如“任务 #2 · 运行 #1”“故障 #12”：群聊只发了结论一段时，提示完整结果在哪里看。
	Ref string
	// BodyTitle、Body 是正文的小标题和 Markdown 内容（调查结论、解决原因）。
	BodyTitle string
	Body      string
	Link      string // 故障页面地址（没配置 public_url 时为空）
	LinkText  string // 链接文字，默认“打开故障页面”（任务结果是“打开这次运行”）
	// Route 是 SimpleOps 网页里的站内地址，例如 #/tasks/3/runs/8、#/incidents/12（不带域名，和 Link 不同，
	// 不受“通知里带不带链接”影响）：网页提醒点开时跳到这里。往外发的渠道不用它。
	Route  string
	Footer string // 最后一行提示
	// Email 是排好版的邮件（标题、纯文本、HTML），收件人由规则决定；为空时用上面的内容拼纯文本。
	Email *Mail
	// Data 是给通用 Webhook 的结构化内容（故障编号、告警名、级别等），原样放进 JSON 的 incident 字段。
	Data map[string]any

	// projectID、environment 是这条消息属于哪个环境：Dispatch / DispatchTo / Remind 发送前填上，网页提醒按它显示环境。
	projectID, environment string
	// recipient 是网页提醒只给谁看，只有 Remind 会填；为空时所有登录的人都看得到。
	recipient string
}

// linkText 返回链接文字。
func (m Message) linkText() string {
	if m.LinkText != "" {
		return m.LinkText
	}
	return "打开故障页面"
}

// plainText 把消息拼成纯文本（没有排版好的邮件时用，例如测试消息）。
func (m Message) plainText() string {
	var b strings.Builder
	if m.Intro != "" {
		b.WriteString(m.Intro + "\n\n")
	}
	for _, f := range m.Fields {
		if f.Value != "" {
			b.WriteString(f.Name + "：" + f.Value + "\n")
		}
	}
	if m.Link != "" {
		b.WriteString(m.linkText() + "：" + m.Link + "\n")
	}
	if m.Body != "" {
		if m.BodyTitle != "" {
			b.WriteString("\n" + m.BodyTitle + "\n\n")
		}
		b.WriteString(m.Body + "\n")
	}
	if m.Footer != "" {
		b.WriteString("\n——\n" + m.Footer + "\n")
	}
	return b.String()
}

// mail 返回要发的邮件。
func (m Message) mail(to []string) Mail {
	if m.Email != nil {
		out := *m.Email
		out.To = to
		return out
	}
	return Mail{To: to, Subject: m.Title, Text: m.plainText()}
}

// truncateNote 加在截断的正文后面。
const truncateNote = "\n\n……（内容较长，完整内容请打开 SimpleOps 页面查看）"

// cutBytes 把文字截到 n 个字节以内，不切断汉字（企业微信按字节限长）。
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	limit := n - len(truncateNote)
	if limit < 0 {
		limit = 0
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return strings.TrimRight(s[:limit], " \n") + truncateNote
}

var (
	mdHeading = regexp.MustCompile(`(?m)^#{1,6}\s+(.+?)\s*#*\s*$`)
	mdBold    = regexp.MustCompile(`\*\*(.+?)\*\*`)
	mdLink    = regexp.MustCompile(`\[([^\]\n]+)\]\((https?://[^)\s]+)\)`)
)

// simpleMarkdown 把正文改成群机器人普遍认得的写法：标题行变成加粗（飞书卡片、Teams 不认 #）。
func simpleMarkdown(s string) string {
	return mdHeading.ReplaceAllString(strings.TrimSpace(s), "**$1**")
}

// slackMarkdown 把 Markdown 改成 Slack / Google Chat 的写法：*加粗*、<地址|文字>。
func slackMarkdown(s string) string {
	s = simpleMarkdown(s)
	s = mdBold.ReplaceAllString(s, "*$1*")
	return mdLink.ReplaceAllString(s, "<$2|$1>")
}
