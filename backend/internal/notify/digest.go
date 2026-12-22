package notify

import (
	"bytes"
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

// 本文件把正文（模型写的结论，Markdown）整理成群聊里好读的样子，以及把 Markdown 排成邮件 HTML。
//
// 群聊（飞书、企业微信、钉钉、Slack、Teams、Google Chat）只发“结论”那一段：
//   - 表格不发：各家群机器人的 Markdown 大多不认表格，原样发出去是一堆竖线；完整表格在邮件和 SimpleOps 页面里看；
//   - 从第二个小标题开始的部分（依据、已查明的事实、建议……）不发，太长时按句子截断，末尾说明完整结果在哪里看；
//   - 去掉群里看不懂或重复的东西：[E1] 来源编号（群里没有来源列表）、任务结论第一行的【正常】【异常】【无法判断】
//     （标题里已经写了）、开头的“结论：”（上面已有“结论”小标题）、引用块的“>”。
// 邮件不截断，表格画成真正的表格（MarkdownToHTML）。

// chatDigestRunes 是群聊里结论最多多少字（到这里按句子截断）。
const chatDigestRunes = 700

var (
	// evidenceMark 是答复里的 [E1] 来源编号
	evidenceMark = regexp.MustCompile(`\s?\[E\d+\]`)
	// verdictMark 是任务结论第一行的判断（可能加粗）
	verdictMark = regexp.MustCompile(`^\s*(\*\*)?【(正常|异常|无法判断)】(\*\*)?\s*`)
	// conclusionLabel 是结论开头的“结论：”“**结论**：”“调查结论：”
	conclusionLabel = regexp.MustCompile(`^\s*(\*\*)?(调查)?结论(\*\*)?\s*[：:]\s*(\*\*)?\s*`)
	// quoteMark 是引用块每行开头的“>”
	quoteMark = regexp.MustCompile(`^\s*>\s?`)
	// headingLine 是 Markdown 标题行，boldLine 是整行加粗（模型常拿它当小标题）
	headingLine = regexp.MustCompile(`^\s*#{1,6}\s+(.+?)\s*#*\s*$`)
	boldLine    = regexp.MustCompile(`^\s*\*\*([^*]+)\*\*\s*[：:]?\s*$`)
	// tableSeparator 是表格的分隔行，例如 |---|:--:|
	tableSeparator = regexp.MustCompile(`^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$`)
)

// mdBlock 是正文里的一块：一段文字（含列表）、一个小标题、一张表格或一段代码。
type mdBlock struct {
	kind  string // text / heading / table / code
	lines []string
}

func (b mdBlock) text() string { return strings.TrimSpace(strings.Join(b.lines, "\n")) }

// splitBlocks 按空行、小标题、表格、代码块把 Markdown 切成块。
func splitBlocks(md string) []mdBlock {
	var blocks []mdBlock
	var cur *mdBlock
	flush := func() {
		if cur != nil && len(cur.lines) > 0 {
			blocks = append(blocks, *cur)
		}
		cur = nil
	}
	start := func(kind string) {
		flush()
		cur = &mdBlock{kind: kind}
	}
	inCode := false
	for _, line := range strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case inCode:
			cur.lines = append(cur.lines, line)
			if strings.HasPrefix(trimmed, "```") {
				inCode = false
				flush()
			}
		case strings.HasPrefix(trimmed, "```"):
			start("code")
			cur.lines = append(cur.lines, line)
			inCode = true
		case trimmed == "":
			flush()
		case headingLine.MatchString(trimmed) || boldLine.MatchString(trimmed):
			start("heading")
			cur.lines = append(cur.lines, trimmed)
			flush()
		case strings.HasPrefix(trimmed, "|"):
			if cur == nil || cur.kind != "table" {
				start("table")
			}
			cur.lines = append(cur.lines, trimmed)
		default:
			if cur == nil || cur.kind != "text" {
				start("text")
			}
			cur.lines = append(cur.lines, line)
		}
	}
	flush()
	// 没有分隔行的“表格”其实是以 | 开头的普通文字
	for i, b := range blocks {
		if b.kind == "table" && !hasSeparator(b.lines) {
			blocks[i].kind = "text"
		}
	}
	return blocks
}

func hasSeparator(lines []string) bool {
	for _, l := range lines {
		if tableSeparator.MatchString(l) {
			return true
		}
	}
	return false
}

// headingText 是小标题的文字（去掉 # 和 **）。
func headingText(line string) string {
	if m := headingLine.FindStringSubmatch(line); m != nil {
		return strings.Trim(strings.TrimSpace(m[1]), "*：: ")
	}
	if m := boldLine.FindStringSubmatch(line); m != nil {
		return strings.TrimSpace(m[1])
	}
	return strings.TrimSpace(line)
}

// CleanBody 去掉正文里群聊、邮件都用不上的东西：[E1] 来源编号、第一行的【正常】【异常】【无法判断】、
// 开头的“结论：”。表格、小标题、引用块保留（邮件照样排版）。
func CleanBody(md string) string {
	md = evidenceMark.ReplaceAllString(md, "")
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	// 判断标记只看开头几行有字的（阶段性答复前面的引用块提示跳过）
	seen := 0
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, ">") {
			continue
		}
		if verdictMark.MatchString(t) {
			lines[i] = verdictMark.ReplaceAllString(t, "")
			break
		}
		if seen++; seen >= 3 {
			break
		}
	}
	out := strings.TrimSpace(strings.Join(lines, "\n"))
	// 去掉判断标记后，第一段可能以“结论：”开头
	return conclusionLabel.ReplaceAllString(out, "")
}

// digest 是整理好的群聊正文。
type digest struct {
	Text   string // Markdown（加粗、列表、代码块），各渠道再转成自己的写法
	Tables int    // 没发的表格数
	Cut    bool   // 后面还有没发的内容（表格、别的小节、截掉的文字）
}

// digestBody 按本文件开头的规则整理正文，只留结论那一段。
func digestBody(md string) digest {
	var d digest
	blocks := splitBlocks(CleanBody(md))
	var out []string
	pending := ""    // 还没输出的小标题：后面有文字才输出，免得只剩一个标题而表格没了
	content := false // 已经输出过文字
blocks:
	for i, b := range blocks {
		switch b.kind {
		case "table":
			d.Tables++
			d.Cut = true
		case "heading":
			if content {
				// 第二个小节开始：后面的都不发，只数一下还有几张表
				for _, rest := range blocks[i:] {
					if rest.kind == "table" {
						d.Tables++
					}
				}
				d.Cut = true
				break blocks
			}
			if t := headingText(b.lines[0]); t == "结论" || t == "调查结论" {
				pending = "" // 上面已经有“结论”小标题了
			} else {
				pending = "**" + t + "**"
			}
		default:
			text := b.text()
			if b.kind == "text" {
				text = stripQuotes(text)
			}
			if text == "" {
				continue
			}
			if pending != "" {
				out = append(out, pending)
				pending = ""
			}
			out = append(out, text)
			content = true
		}
	}
	d.Text = strings.Join(out, "\n\n")
	if utf8.RuneCountInString(d.Text) > chatDigestRunes {
		d.Text = cutAtSentence(d.Text, chatDigestRunes)
		if strings.Count(d.Text, "```")%2 == 1 {
			d.Text += "\n```" // 截在代码块中间：补上结尾，后面的内容才不会都排成代码
		}
		d.Cut = true
	}
	return d
}

// stripQuotes 去掉引用块每行开头的“>”（飞书卡片等不认引用，原样显示成“>”）。
func stripQuotes(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = quoteMark.ReplaceAllString(l, "")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// cutAtSentence 截到 n 个字以内，尽量停在句号、分号或换行处，再加“……”。
func cutAtSentence(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := n
	for i := n - 1; i > n/2; i-- {
		if strings.ContainsRune("。；！？\n", r[i]) {
			cut = i + 1
			break
		}
	}
	return strings.TrimRight(string(r[:cut]), " \n") + "……"
}

// chatBody 是群聊里显示的正文：结论那一段，后面有没发的内容时说明完整结果在哪里看。
func (m Message) chatBody() string {
	d := digestBody(m.Body)
	if !d.Cut {
		return d.Text
	}
	what := "完整结果"
	if d.Tables > 0 {
		what = "完整结果和 " + strconv.Itoa(d.Tables) + " 张表格"
	}
	var where string
	switch {
	case m.Link != "":
		where = "请点下面的“" + m.linkText() + "”查看"
	case m.Ref != "":
		where = "请在 SimpleOps 打开「" + m.Ref + "」查看"
	default:
		where = "请在 SimpleOps 里查看"
	}
	note := "（" + what + where + "）"
	if d.Text == "" {
		return note
	}
	return d.Text + "\n\n" + note
}

// mailMarkdown 把正文（Markdown）转成邮件 HTML。不开启 unsafe：正文里夹带的原始 HTML 不会原样输出。
var mailMarkdown = goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough))

// mailStyles 给常见标签加上内联样式。邮件客户端大多不认 <style>，只能写在标签上。
var mailStyles = strings.NewReplacer(
	"<pre>", `<pre style="background:#f1eee6;padding:8px 10px;border-radius:6px;overflow-x:auto;font-size:12.5px;line-height:1.5">`,
	"<code>", `<code style="background:#f1eee6;padding:1px 4px;border-radius:4px;font-size:12.5px">`,
	"<table>", `<table cellpadding="5" style="border-collapse:collapse;font-size:13px;margin:8px 0">`,
	"<th>", `<th style="border:1px solid #e3dfd3;background:#f3f1ea;text-align:left">`,
	"<td>", `<td style="border:1px solid #e3dfd3">`,
	"<blockquote>", `<blockquote style="margin:8px 0;padding:2px 12px;border-left:3px solid #cfcabb;color:#75726a">`,
	// 结论里的小标题比邮件自己的“结论”标题小一号
	"<h1>", `<h1 style="font-size:15px;margin:14px 0 6px">`,
	"<h2>", `<h2 style="font-size:15px;margin:14px 0 6px">`,
	"<h3>", `<h3 style="font-size:14.5px;margin:14px 0 6px">`,
	"<h4>", `<h4 style="font-size:14px;margin:12px 0 4px">`,
)

// MarkdownToHTML 把正文排成邮件 HTML（表格、代码块、引用都带内联样式）；转换失败时退回纯文本（保留换行）。
func MarkdownToHTML(md string) string {
	var buf bytes.Buffer
	if err := mailMarkdown.Convert([]byte(md), &buf); err != nil {
		return `<div style="white-space:pre-wrap">` + html.EscapeString(md) + `</div>`
	}
	return mailStyles.Replace(buf.String())
}

// SplitPartial 把阶段性答复开头程序加的提示（引用块“> 本轮查询已达到 token 上限……下面是……**阶段性答复**……”，
// 见 agent.partialNotice）拿出来，换成一句短的，例如“到达 token 上限，下面是阶段性结论”。
// 返回这句和去掉提示后的正文；不是阶段性答复时 note 为空、正文原样返回。
// 群聊把这句放在概要行里，邮件放在结论上面，免得一大段引用占掉结论的位置。
func SplitPartial(md string) (note, rest string) {
	md = strings.TrimSpace(strings.ReplaceAll(md, "\r\n", "\n"))
	if !strings.HasPrefix(md, ">") {
		return "", md
	}
	head, tail, _ := strings.Cut(md, "\n\n")
	if !strings.Contains(head, "阶段性答复") {
		return "", md
	}
	reason := strings.ReplaceAll(stripQuotes(head), "**", "")
	reason = strings.Join(strings.Fields(reason), " ")
	if i := strings.Index(reason, "，下面是"); i > 0 {
		reason = reason[:i]
	}
	for _, lead := range []string{"本轮查询已经达到", "本轮查询已达到"} {
		if strings.HasPrefix(reason, lead) {
			reason = "到达 " + strings.TrimSpace(strings.TrimPrefix(reason, lead))
			break
		}
	}
	return reason + "，下面是阶段性结论", strings.TrimSpace(tail)
}
