package evidence

import (
	"regexp"
	"strconv"
	"strings"
)

// 本文件把模型写法不标准的来源编号统一成 [E1][E2]。
//
// 提示词要求一个编号一对方括号，但模型常常合写：[E1, E2]、[E1、E3]、[E2-E4]，或者换成别的括号：【E1】、（E1）。
// 后面整理编号、核对来源、页面上能点的小标签都只认 [E1]，不统一的话这几处引用在页面上点不开，
// 编号重排时也不跟着换，会指到别的来源上。所以答完以后先统一写法，存进库的就是标准写法，后面都不用再认各种变体。
//
// 只改“括号里除了编号和分隔符没有别的”的写法。代码块和行内代码不动：里面的 [E1] 可能就是代码。

// citationGroup 匹配一对括号里只有编号、分隔符的一段。括号里具体写了什么由 splitCitations 再看。
var citationGroup = regexp.MustCompile(`[\[【(（][ \t]*[EM]\d{1,4}(?:[ \t,，、;；/|&+\-–—~～至到和及与]|and|[EM]?\d{1,4})*[\]】)）]`)

// citationItem 匹配一个编号和它前面的分隔符：第 1 组是分隔符，第 2 组是 E 或 M（合写时后面的可以省），第 3 组是数字。
var citationItem = regexp.MustCompile(`^((?:[ \t,，、;；/|&+\-–—~～至到和及与]|and)*)([EM]?)(\d{1,4})`)

// maxCitationRange 是 [E2-E5] 这种范围最多展开几个：再大多半是写错了，只留两头。
const maxCitationRange = 20

// NormalizeCitations 把合写的、换了括号的来源编号统一成 [E1][E2]。items 是本轮的证据：
//   - 方括号里的合写都拆开，里面有本轮不存在的编号也拆，后面核对来源时会指出来；
//   - 【E1】、（E1）、(E1) 在正文里也可能是别的意思（报错代码、接口名、型号），每个编号都是本轮的证据才换。
//
// 换错了会改掉事实，而且改完就存进库、找不回原文，所以拿不准的一律不动（见 splitCitations）。
func NormalizeCitations(text string, items []Evidence) string {
	known := make(map[string]bool, len(items))
	for _, item := range items {
		known[item.ID] = true
	}
	return outsideCode(text, func(part string) string {
		return citationGroup.ReplaceAllStringFunc(part, func(group string) string {
			square := strings.HasPrefix(group, "[") && strings.HasSuffix(group, "]")
			ids := splitCitations(group, square)
			if len(ids) == 0 {
				return group
			}
			for _, id := range ids {
				if !square && !known[id] {
					return group
				}
			}
			return "[" + strings.Join(ids, "][") + "]"
		})
	})
}

// splitCitations 把一段括号拆成编号，例如“[E1, 3-4]”拆成 E1、E3、E4。写法看不懂时返回空，原文不动。
// 后面的编号省了字母时，“E1/0/1”是交换机接口名，“（E3-14）”多半是型号（square 为 false 是圆括号和【】），都不当编号。
func splitCitations(group string, square bool) []string {
	runes := []rune(group)
	rest := strings.TrimSpace(string(runes[1 : len(runes)-1]))
	var ids []string
	seen := map[string]bool{}
	add := func(kind string, n int) {
		id := kind + strconv.Itoa(n)
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	kind, last := "", 0
	for rest != "" {
		m := citationItem.FindStringSubmatch(rest)
		if m == nil {
			return nil
		}
		rest = strings.TrimSpace(rest[len(m[0]):])
		sep := strings.TrimSpace(m[1])
		n, _ := strconv.Atoi(m[3])
		if kind != "" && sep == "" && m[2] == "" { // “E1 2”：说不清是两个编号还是别的
			return nil
		}
		if m[2] == "" && (strings.ContainsAny(sep, "/|&+") || !square && strings.ContainsAny(sep, "-–—~～")) {
			return nil
		}
		isRange := sep != "" && strings.Trim(sep, "-–—~～至到 \t") == ""
		if isRange && (m[2] == "" || m[2] == kind) {
			if m[2] == "" && n-last > maxCitationRange { // “E5-2680”是型号，不是范围
				return nil
			}
			for i := last + 1; i < n && n-last <= maxCitationRange; i++ {
				add(kind, i)
			}
		}
		if m[2] != "" {
			kind = m[2]
		}
		add(kind, n)
		last = n
	}
	return ids
}

// outsideCode 只对代码以外的文字调用 fn：跳过 ``` 或 ~~~ 围起来的代码块，和一行里用反引号括起来的代码。
func outsideCode(text string, fn func(string) string) string {
	lines := strings.SplitAfter(text, "\n")
	fence := ""
	for i, line := range lines {
		trimmed := strings.TrimLeft(line, " \t>")
		switch {
		case fence != "":
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		case strings.HasPrefix(trimmed, "```") && !strings.Contains(strings.TrimLeft(trimmed, "`"), "`"): // 同一行就闭合的是行内代码
			fence = "```"
			continue
		case strings.HasPrefix(trimmed, "~~~"):
			fence = "~~~"
			continue
		}
		// 成对的反引号之间是行内代码；多出来的一个反引号当普通字符
		parts := strings.Split(line, "`")
		for j := range parts {
			if j%2 == 0 || j == len(parts)-1 {
				parts[j] = fn(parts[j])
			}
		}
		lines[i] = strings.Join(parts, "`")
	}
	return strings.Join(lines, "")
}
