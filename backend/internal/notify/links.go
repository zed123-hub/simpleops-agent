package notify

import (
	"net"
	"net/url"
	"regexp"
	"strings"
)

// 通知里不带内部系统的真实链接。
//
// 通知会经过邮箱服务商和飞书、钉钉、Slack 这类外部平台，还可能被转发。Grafana、Prometheus、MCP 服务、
// 项目方系统的地址一旦写进去，就等于把内网结构交给了第三方。所以发出去之前统一处理：
//   - 只保留 SimpleOps 自己的页面链接（和 Message.Link 同一个地址开头；页面要登录才能看）；
//   - 其他带协议的地址（http、https、ftp、ssh……）一律换成“（链接已隐藏）”，Markdown / HTML 链接只留文字；
//   - 来源的查询内容和核对链接只在 SimpleOps 页面里看（故障通知那边不再写进来）。
//
// IP 地址也不发（主机名可以保留，IP 不显示）：IPv4、IPv6 换成“（IP 已隐藏）”，端口留着；
// 主机名、对象名照常显示，看通知的人靠它知道是哪台机器。SimpleOps 自己的页面链接里的 IP 不动（链接要能打开）。

// LinkHidden 是隐藏掉的地址换成的文字。
const LinkHidden = "（链接已隐藏）"

// IPHidden 是隐藏掉的 IP 换成的文字。
const IPHidden = "（IP 已隐藏）"

var (
	// mdAnyLink 匹配 Markdown 链接和图片：[文字](地址)、![说明](<地址> "标题")。
	mdAnyLink = regexp.MustCompile(`!?\[([^\]\n]*)\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"\n]*")?\s*\)`)
	// angleLink 匹配 <地址> 这种自动链接，以及 Slack 的 <地址|文字>。
	angleLink = regexp.MustCompile(`<([a-zA-Z][a-zA-Z0-9+.\-]*://[^>\s|]+)(?:\|([^>\n]*))?>`)
	// bareLink 匹配正文里直接写的地址：带协议的都算。到空白、引号、尖括号、右括号和中文标点为止。
	bareLink = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.\-]*://[^\s<>"'` + "`" + `)\]）】」』，。；、！？]+`)
	// htmlAnchor、htmlImage 匹配邮件 HTML 里的 <a href="…">文字</a> 和 <img src="…">。
	htmlAnchor = regexp.MustCompile(`(?is)<a\s[^>]*?href\s*=\s*"([^"]*)"[^>]*>(.*?)</a>`)
	htmlImage  = regexp.MustCompile(`(?is)<img\s[^>]*?src\s*=\s*"([^"]*)"[^>]*>`)
	// ipv4 匹配点分十进制的 IPv4；ipv6Candidate 先粗找由十六进制和冒号组成的一段，再用 net.ParseIP 确认（见 maskIPs）。
	ipv4          = regexp.MustCompile(`\b(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(?:\.(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}\b`)
	ipv6Candidate = regexp.MustCompile(`[0-9A-Fa-f:]*:[0-9A-Fa-f:]*:[0-9A-Fa-f:.]*`)
	// hasScheme 判断地址是不是带协议的绝对地址（相对地址、#锚点不暴露主机，不用处理）。
	hasScheme = regexp.MustCompile(`^(?i)([a-z][a-z0-9+.\-]*:)?//`)
)

// linkGuard 记着可以保留的地址开头（SimpleOps 自己的页面），没有时全部隐藏。
type linkGuard struct{ origin string }

// newLinkGuard 从 SimpleOps 的页面地址（例如通知里“打开故障页面”的链接）取出“协议://主机:端口”。
func newLinkGuard(siteLink string) linkGuard {
	u, err := url.Parse(strings.TrimSpace(siteLink))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return linkGuard{}
	}
	return linkGuard{origin: strings.ToLower(u.Scheme + "://" + u.Host)}
}

// keep 判断这个地址能不能留下：只有 SimpleOps 自己的页面可以。
func (g linkGuard) keep(addr string) bool {
	if g.origin == "" {
		return false
	}
	a := strings.ToLower(strings.TrimSpace(addr))
	if !strings.HasPrefix(a, g.origin) {
		return false
	}
	rest := a[len(g.origin):]
	// 防止 http://simpleops.example.com.evil.net 这种借前缀混过去：主机名后面只能是结尾、/、#、?。
	return rest == "" || strings.ContainsAny(rest[:1], "/#?")
}

// text 处理一段 Markdown 或纯文字：先隐藏链接，再隐藏 IP。
func (g linkGuard) text(s string) string {
	return g.maskIPs(g.links(s))
}

// links 隐藏一段 Markdown 或纯文字里的链接。
func (g linkGuard) links(s string) string {
	if !strings.Contains(s, "//") {
		return s
	}
	s = mdAnyLink.ReplaceAllStringFunc(s, func(m string) string {
		sub := mdAnyLink.FindStringSubmatch(m)
		label, addr := strings.TrimSpace(sub[1]), sub[2]
		if !hasScheme.MatchString(addr) || g.keep(addr) {
			return m
		}
		if strings.Contains(label, "//") {
			return LinkHidden // 链接文字本身就是地址
		}
		return label + LinkHidden
	})
	s = angleLink.ReplaceAllStringFunc(s, func(m string) string {
		sub := angleLink.FindStringSubmatch(m)
		if g.keep(sub[1]) {
			return m
		}
		return strings.TrimSpace(sub[2]) + LinkHidden
	})
	return g.bare(s)
}

// bare 隐藏直接写出来的地址。末尾的英文句点、逗号、冒号等算句子的标点，留在原处。
func (g linkGuard) bare(s string) string {
	return bareLink.ReplaceAllStringFunc(s, func(m string) string {
		addr := strings.TrimRight(m, ".,:;!?")
		if g.keep(addr) {
			return m
		}
		return LinkHidden + m[len(addr):]
	})
}

// maskIPs 把 IP 换成“（IP 已隐藏）”。留下来的链接（SimpleOps 自己的页面）原样跳过，链接里的 IP 不动。
func (g linkGuard) maskIPs(s string) string {
	if !strings.ContainsAny(s, ".:") {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range bareLink.FindAllStringIndex(s, -1) {
		b.WriteString(maskIPText(s[last:loc[0]]))
		b.WriteString(s[loc[0]:loc[1]]) // 到这一步还在的链接都是可以保留的
		last = loc[1]
	}
	b.WriteString(maskIPText(s[last:]))
	return b.String()
}

// maskIPText 隐藏一段不含链接的文字里的 IPv4 和 IPv6。
func maskIPText(s string) string {
	s = ipv4.ReplaceAllString(s, IPHidden)
	if strings.Count(s, ":") < 2 {
		return s
	}
	return ipv6Candidate.ReplaceAllStringFunc(s, func(m string) string {
		core := strings.Trim(m, ":.")
		// 时间（15:04:05）、比例（1:2:3）也长这样：只有带“::”或者 8 段齐全、而且能解析成 IPv6 的才算。
		if strings.Count(core, ":") < 2 || (!strings.Contains(core, "::") && strings.Count(core, ":") < 7) {
			return m
		}
		if ip := net.ParseIP(core); ip == nil || ip.To4() != nil && !strings.Contains(core, "::") {
			return m
		}
		return strings.Replace(m, core, IPHidden, 1)
	})
}

// html 处理排好版的邮件 HTML：外部链接只留文字，外部图片去掉，再隐藏文字里的地址和 IP。
func (g linkGuard) html(s string) string {
	if !strings.Contains(s, "//") {
		return g.maskIPs(s)
	}
	s = htmlAnchor.ReplaceAllStringFunc(s, func(m string) string {
		sub := htmlAnchor.FindStringSubmatch(m)
		if !hasScheme.MatchString(sub[1]) || g.keep(sub[1]) {
			return m
		}
		return sub[2] + LinkHidden
	})
	s = htmlImage.ReplaceAllStringFunc(s, func(m string) string {
		if g.keep(htmlImage.FindStringSubmatch(m)[1]) {
			return m
		}
		return LinkHidden
	})
	return g.maskIPs(g.bare(s))
}

// value 处理 Webhook 结构化内容里的值：字符串、列表、嵌套的对象都要看（复制一份，不改原来的）。
func (g linkGuard) value(v any) any {
	switch x := v.(type) {
	case string:
		return g.text(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = g.value(item)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(x))
		for i, item := range x {
			out[i], _ = g.value(item).(map[string]any)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = g.value(item)
		}
		return out
	case []string:
		out := make([]string, len(x))
		for i, item := range x {
			out[i] = g.text(item)
		}
		return out
	}
	return v
}

// StripLinks 把一段文字里除 SimpleOps 自己页面以外的地址都换成“（链接已隐藏）”，IP 换成“（IP 已隐藏）”。
// siteLink 是任意一个 SimpleOps 页面地址（只看协议、主机和端口），为空时全部隐藏。
// 故障、任务在拼通知内容时先用它处理正文；发送前 Message.withoutLinks 还会再整体过一遍。
func StripLinks(s, siteLink string) string {
	return newLinkGuard(siteLink).text(s)
}

// withoutLinks 返回去掉外部链接后的消息副本（各渠道发送前都调用，同一条消息会并发发给多个渠道，所以不改原来的）。
func (m Message) withoutLinks() Message {
	g := newLinkGuard(m.Link)
	out := m
	out.Title = g.text(m.Title)
	out.Intro = g.text(m.Intro)
	out.Meta = g.text(m.Meta)
	out.BodyTitle = g.text(m.BodyTitle)
	out.Body = g.text(m.Body)
	out.Footer = g.text(m.Footer)
	if len(m.Fields) > 0 {
		out.Fields = make([]Field, len(m.Fields))
		for i, f := range m.Fields {
			out.Fields[i] = Field{Name: f.Name, Value: g.text(f.Value)}
		}
	}
	if m.Email != nil {
		mail := *m.Email
		mail.Subject = g.text(mail.Subject)
		mail.Text = g.text(mail.Text)
		mail.HTML = g.html(mail.HTML)
		out.Email = &mail
	}
	if m.Data != nil {
		out.Data, _ = g.value(m.Data).(map[string]any)
	}
	if !g.keep(m.Link) {
		out.Link = "" // Link 只该是 SimpleOps 页面；解析不出主机的地址不发
	}
	return out
}
