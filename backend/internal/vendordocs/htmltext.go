package vendordocs

import (
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

// htmlToText 把发布说明页（HTML）转成带标题标记的纯文字：去掉脚本、样式、导航、页眉页脚，
// 标题行前加 #，列表项前加 -，块级元素之间换行。有 <main> 或 <article> 时只取它。
func htmlToText(src string) string {
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		return ""
	}
	root := find(doc, func(n *html.Node) bool { return n.Type == html.ElementNode && n.Data == "main" })
	if root == nil {
		root = find(doc, func(n *html.Node) bool { return n.Type == html.ElementNode && n.Data == "article" })
	}
	if root == nil {
		root = doc
	}
	var b strings.Builder
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "noscript", "nav", "header", "footer", "svg", "form", "button":
				return
			case "h1", "h2", "h3", "h4", "h5", "h6":
				b.WriteString("\n\n" + strings.Repeat("#", int(n.Data[1]-'0')) + " ")
			case "li":
				b.WriteString("\n- ")
			case "br":
				b.WriteString("\n")
			case "p", "div", "section", "table", "tr", "pre", "ul", "ol", "dl", "dt", "dd", "blockquote":
				b.WriteString("\n")
			case "td", "th":
				b.WriteString(" ")
			}
		}
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "p", "div", "section", "table", "tr", "pre", "ul", "ol", "h1", "h2", "h3", "h4", "h5", "h6", "blockquote":
				b.WriteString("\n")
			}
		}
	}
	walk(root)
	return tidyText(b.String())
}

var (
	spaceRun = regexp.MustCompile(`[ \t\r\f\v\x{00a0}]+`)
	blankRun = regexp.MustCompile(`\n{3,}`)
)

// tidyText 合并空白、去掉行首尾空格、最多保留一个空行。
func tidyText(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(spaceRun.ReplaceAllString(l, " "))
	}
	return strings.TrimSpace(blankRun.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}

func find(n *html.Node, match func(*html.Node) bool) *html.Node {
	if match(n) {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if r := find(c, match); r != nil {
			return r
		}
	}
	return nil
}
