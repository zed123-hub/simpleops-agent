package rag

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// 关键词检索的分词在 Agent 里做，结果写成带位置的 tsvector 存进片段表（见 docs/design/12 3.6 节）。
//
// 为什么不用 PostgreSQL 自带的分词？它不会切中文；常用的中文分词扩展在云数据库上多半装不了。
// 自己分词后直接写 tsvector，不依赖任何额外扩展，内置和外部数据库行为完全一样。
//
// 分词规则：
//   - 中文：连续汉字按相邻两字切（“磁盘满了” → 磁盘、盘满、满了），单个汉字单独成词；
//   - 英文、数字、服务名：按连续的字母数字（含 . _ -）切，转小写，整体保留
//     （node_exporter、10.0.0.1、crond.service），另外把 . _ - 隔开的各部分也各算一个词，
//     这样搜 “node exporter” 也能命中 node_exporter；
//   - 长度为 1 的英文词（如 a）没有区分度，丢弃。

// tokenizeAll 按出现顺序返回全部词（不去重），用于生成带位置的 tsvector。
func tokenizeAll(text string) []string {
	var terms []string
	var word []rune // 正在拼的英文词
	var han []rune  // 正在拼的连续汉字

	flushWord := func() {
		if len(word) > 1 {
			whole := strings.ToLower(strings.Trim(string(word), "._-"))
			if len([]rune(whole)) > 1 {
				terms = append(terms, whole)
				parts := strings.FieldsFunc(whole, func(r rune) bool { return r == '.' || r == '_' || r == '-' })
				if len(parts) > 1 {
					for _, p := range parts {
						if len([]rune(p)) > 1 {
							terms = append(terms, p)
						}
					}
				}
			}
		}
		word = word[:0]
	}
	flushHan := func() {
		if len(han) == 1 {
			terms = append(terms, string(han))
		}
		for i := 0; i+1 < len(han); i++ {
			terms = append(terms, string(han[i:i+2]))
		}
		han = han[:0]
	}

	for _, ch := range text {
		switch {
		case unicode.Is(unicode.Han, ch):
			flushWord()
			han = append(han, ch)
		case unicode.IsLetter(ch) || unicode.IsDigit(ch) || ch == '.' || ch == '_' || ch == '-':
			flushHan()
			word = append(word, ch)
		default:
			flushWord()
			flushHan()
		}
	}
	flushWord()
	flushHan()
	return terms
}

// tokenize 返回去重后的词（问题分词用）。
func tokenize(text string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range tokenizeAll(text) {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// tsvector 里每个词最多记多少个位置（PostgreSQL 的上限是 256），位置号最大 16383。
const (
	maxPositionsPerTerm = 64
	maxPosition         = 16383
)

// buildTSVector 生成一个片段的 tsvector 文字形式，例如 'pod':1A,7 '重启':2A。
//
// 标题（文档标题 + 章节标题）里的词带权重 A，正文里的词不带权重（D）。
// ts_rank_cd 打分时 A 的权重最高：标题里出现的词通常最能概括这一段讲什么。
func buildTSVector(title, body string) string {
	positions := map[string][]string{}
	order := []string{}
	pos := 0
	add := func(terms []string, weight string) {
		for _, t := range terms {
			pos++
			if pos > maxPosition {
				return
			}
			if _, ok := positions[t]; !ok {
				order = append(order, t)
			}
			if len(positions[t]) < maxPositionsPerTerm {
				positions[t] = append(positions[t], fmt.Sprintf("%d%s", pos, weight))
			}
		}
	}
	add(tokenizeAll(title), "A")
	add(tokenizeAll(body), "")

	sort.Strings(order) // 顺序不影响结果，排序只是让同样的内容生成同样的文字
	var b strings.Builder
	for i, t := range order {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(quoteLexeme(t))
		b.WriteByte(':')
		b.WriteString(strings.Join(positions[t], ","))
	}
	return b.String()
}

// buildTSQuery 把问题变成 tsquery 文字形式：各个词之间是“或”，命中的词越多、越集中，得分越高。
// 问题里没有可用的词时返回空字符串。
func buildTSQuery(question string) string {
	terms := tokenize(question)
	if len(terms) > 64 {
		terms = terms[:64] // 太长的问题只取前面的词，避免查询过大
	}
	quoted := make([]string, len(terms))
	for i, t := range terms {
		quoted[i] = quoteLexeme(t)
	}
	return strings.Join(quoted, " | ")
}

// quoteLexeme 给词加单引号；词里的单引号和反斜杠按 tsvector 的规则转义。
func quoteLexeme(t string) string {
	t = strings.ReplaceAll(t, `\`, `\\`)
	t = strings.ReplaceAll(t, `'`, `''`)
	return "'" + t + "'"
}
