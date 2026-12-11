package productdocs

import (
	"regexp"
	"strings"
)

// 目录页的写法（docs/manual/<语言>/index.md）：每页一行 Markdown 链接，后面跟一句说明，例如
//
//	- [MCP 接入](resources-mcp.md)：在资源管理里接 GitHub、GitLab、Grafana 等 MCP 服务。关键词：MCP、GitHub、凭据
//
// 链接目标是同目录下的 <页名>.md；指向别处的链接（外部网址、子目录）不算目录项。

// indexLinkPattern 匹配目录里的链接：[标题](页名.md)。
var indexLinkPattern = regexp.MustCompile(`\[([^\]]+)\]\(\s*(?:\./)?([^)\s]+)\.md\s*\)`)

// parseIndex 从目录页解析出页列表，按出现顺序，去重，跳过目录自己。
func parseIndex(content string) []Entry {
	var entries []Entry
	seen := map[string]bool{IndexPage: true}
	for _, m := range indexLinkPattern.FindAllStringSubmatch(content, -1) {
		name := strings.ToLower(m[2])
		if !pageNamePattern.MatchString(name) || seen[name] {
			continue
		}
		seen[name] = true
		entries = append(entries, Entry{Name: name, Title: strings.TrimSpace(m[1])})
	}
	return entries
}

// headingLine 匹配 Markdown 标题行，捕获级别和文字。
var headingLine = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*#*\s*$`)

// outline 返回第一个一级标题和二、三级小节标题。代码块里的 # 不算。
func outline(content string) (title string, headings []string) {
	inCode := false
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inCode = !inCode
			continue
		}
		if inCode {
			continue
		}
		m := headingLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		switch level := len(m[1]); {
		case level == 1 && title == "":
			title = m[2]
		case level == 2 || level == 3:
			headings = append(headings, m[2])
		}
	}
	return title, headings
}

// Section 取出标题包含 heading 的那一小节（到下一个同级或更高级标题为止）。找不到返回 false。
// 比较时不分大小写、忽略首尾空白。
func Section(content, heading string) (string, bool) {
	want := strings.ToLower(strings.TrimSpace(heading))
	if want == "" {
		return "", false
	}
	lines := strings.Split(content, "\n")
	start, level := -1, 0
	inCode := false
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inCode = !inCode
			continue
		}
		if inCode {
			continue
		}
		m := headingLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if start >= 0 {
			if len(m[1]) <= level {
				return strings.TrimSpace(strings.Join(lines[start:i], "\n")), true
			}
			continue
		}
		if strings.Contains(strings.ToLower(m[2]), want) {
			start, level = i, len(m[1])
		}
	}
	if start < 0 {
		return "", false
	}
	return strings.TrimSpace(strings.Join(lines[start:], "\n")), true
}

// Vocabulary 是目录页里的页标题和“关键词：”后面列的词。
// 对话服务用它判断问题是不是在问 SimpleOps 本身，是的话第一步先查官方手册（见 chat/lookup.go）。
type Vocabulary struct {
	Titles   []string // 页标题，例如“安全与数据去向”
	Keywords []string // 关键词，例如“上手检查”“Prometheus”
}

// keywordsPattern 匹配目录行末尾的关键词列表（中文“关键词：”，英文“Keywords:”）。
var keywordsPattern = regexp.MustCompile(`(?:关键词[：:]|(?i)keywords:)\s*(.+)$`)

// parseVocabulary 从目录页解析出页标题和关键词，去重。
func parseVocabulary(content string) Vocabulary {
	var v Vocabulary
	seen := map[string]bool{}
	add := func(list *[]string, word string) {
		word = strings.TrimSpace(strings.Trim(strings.TrimSpace(word), "。.;；"))
		if word == "" || seen[strings.ToLower(word)] {
			return
		}
		seen[strings.ToLower(word)] = true
		*list = append(*list, word)
	}
	for _, e := range parseIndex(content) {
		add(&v.Titles, e.Title)
	}
	for _, line := range strings.Split(content, "\n") {
		m := keywordsPattern.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		for _, word := range regexp.MustCompile(`[、,，]`).Split(m[1], -1) {
			add(&v.Keywords, word)
		}
	}
	return v
}
