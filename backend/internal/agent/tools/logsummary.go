package tools

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/sensitive"
	"github.com/zed123-hub/simpleops-agent/internal/textclean"
)

// 本文件把 Loki 返回的几百行日志压缩成模型读得过来的摘要：
//
//  1. 每行先去掉不可打印字节、给密码令牌打码（日志里经常带连接串、Authorization 头）；
//  2. 把时间、IP、UUID、十六进制串、数字换成占位符，得到“模式”，同一模式的行归成一组并计数；
//  3. 每组记下级别（错误 / 警告 / 其它）、第一次和最后一次出现的时间、最新一行原文；
//  4. 另外留最近的若干行原文，模型能看到真实的上下文。
//
// 模型读“connection refused 出现 213 次，09:02–09:15”比读 213 行重复日志准确得多，也省 token。

// 交给模型的规模上限。
const (
	maxLogPatterns  = 20  // 最多列出多少个模式
	maxRecentLines  = 15  // 最多附上多少行最近的原文
	maxLogLineRunes = 400 // 一行原文最多保留多少个字符
	maxPatternRunes = 200 // 一个模式最多保留多少个字符
	maxStreamGroups = 8   // 最多列出多少个日志流（按行数排）
)

// logLine 是整理过（已打码）的一行日志。
type logLine struct {
	Time   time.Time
	Stream string // 这行所在日志流的标签，{app="api", host="web-01"}
	Line   string
	Level  string // error / warn / 空
}

// logPattern 是一组相似的日志行。
type logPattern struct {
	Pattern string `json:"pattern"`
	Count   int    `json:"count"`
	Level   string `json:"level,omitempty"`
	First   string `json:"first"`
	Last    string `json:"last"`
	Example string `json:"example"` // 这组里最新的一行原文
	last    time.Time
}

// streamCount 是一个日志流在结果里有多少行。
type streamCount struct {
	Labels string `json:"labels"`
	Lines  int    `json:"lines"`
}

// recentLine 是附给模型的一行最近的原文。
type recentLine struct {
	Time   string `json:"time"`
	Stream string `json:"stream,omitempty"` // 结果里只有一个日志流时省略
	Line   string `json:"line"`
}

// logSummary 是整段日志的摘要。
type logSummary struct {
	Lines         int            `json:"lines"`
	Levels        map[string]int `json:"levels"`
	Streams       []streamCount  `json:"streams"`
	Patterns      []logPattern   `json:"patterns"`
	PatternsTotal int            `json:"patterns_total"`
	Recent        []recentLine   `json:"recent"`
	Masked        int            `json:"masked,omitempty"` // 打码了几处
}

var (
	reLogTimestamp = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?`)
	reLogClock     = regexp.MustCompile(`\b\d{1,2}:\d{2}:\d{2}(?:[.,]\d+)?\b`)
	reLogUUID      = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	reLogIPv4      = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?\b`)
	reLogHex       = regexp.MustCompile(`(?i)\b0x[0-9a-f]+\b|\b[0-9a-f]*[a-f][0-9a-f]*[0-9][0-9a-f]*\b|\b[0-9a-f]*[0-9][0-9a-f]*[a-f][0-9a-f]*\b`)
	reLogNumber    = regexp.MustCompile(`\b\d+(?:\.\d+)?(?:ms|us|µs|ns|s|m|h|d|kb|mb|gb|tb|b|k|%)?\b`)
	reLogSpaces    = regexp.MustCompile(`\s+`)
	reLogError     = regexp.MustCompile(`(?i)\b(error|err|fatal|panic|crit|critical|emerg|emergency|alert|exception|traceback|severe)\b`)
	reLogWarn      = regexp.MustCompile(`(?i)\b(warn|warning)\b`)
)

// levelLabels 是日志采集程序常用来标级别的标签名，有它就不用猜。
var levelLabels = []string{"level", "detected_level", "severity", "lvl", "loglevel"}

// logPatternOf 把一行日志变成模式：可变的部分换成占位符。
func logPatternOf(line string) string {
	p := reLogTimestamp.ReplaceAllString(line, "<时间>")
	p = reLogClock.ReplaceAllString(p, "<时间>")
	p = reLogUUID.ReplaceAllString(p, "<uuid>")
	p = reLogIPv4.ReplaceAllString(p, "<ip>")
	p = reLogHex.ReplaceAllStringFunc(p, func(s string) string {
		if len(s) >= 8 || strings.HasPrefix(strings.ToLower(s), "0x") {
			return "<hex>"
		}
		return s
	})
	p = reLogNumber.ReplaceAllString(p, "<n>")
	p = strings.TrimSpace(reLogSpaces.ReplaceAllString(p, " "))
	return truncateRunes(p, maxPatternRunes)
}

// logLevelOf 判断一行日志的级别：先看标签，再看内容里的关键字。
func logLevelOf(labels map[string]string, line string) string {
	for _, key := range levelLabels {
		if v := strings.ToLower(labels[key]); v != "" {
			switch {
			case strings.HasPrefix(v, "err"), strings.HasPrefix(v, "crit"), strings.HasPrefix(v, "fatal"),
				strings.HasPrefix(v, "emerg"), strings.HasPrefix(v, "alert"), v == "panic":
				return "error"
			case strings.HasPrefix(v, "warn"):
				return "warn"
			default:
				return ""
			}
		}
	}
	switch {
	case reLogError.MatchString(line):
		return "error"
	case reLogWarn.MatchString(line):
		return "warn"
	}
	return ""
}

// levelRank 用来排序：错误在前，警告其次。
func levelRank(level string) int {
	switch level {
	case "error":
		return 0
	case "warn":
		return 1
	}
	return 2
}

// summarizeLogs 把日志行归并成摘要。lines 里的每行都已经打过码。
func summarizeLogs(lines []logLine, location *time.Location) logSummary {
	sum := logSummary{Lines: len(lines), Levels: map[string]int{"error": 0, "warn": 0, "other": 0}}
	if len(lines) == 0 {
		return sum
	}
	// 按时间从新到旧
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].Time.After(lines[j].Time) })

	streams := map[string]int{}
	groups := map[string]*logPattern{}
	var order []string
	format := func(t time.Time) string { return t.In(location).Format("2006-01-02 15:04:05") }
	for _, l := range lines {
		streams[l.Stream]++
		if l.Level == "" {
			sum.Levels["other"]++
		} else {
			sum.Levels[l.Level]++
		}
		key := logPatternOf(l.Line)
		g, ok := groups[key]
		if !ok {
			// 遍历是从新到旧，所以第一次遇到的就是这组最新的一行
			g = &logPattern{Pattern: key, Level: l.Level, Last: format(l.Time), last: l.Time,
				Example: truncateRunes(l.Line, maxLogLineRunes)}
			groups[key] = g
			order = append(order, key)
		}
		g.Count++
		g.First = format(l.Time)
		if levelRank(l.Level) < levelRank(g.Level) {
			g.Level = l.Level
		}
	}

	for labels, n := range streams {
		sum.Streams = append(sum.Streams, streamCount{Labels: labels, Lines: n})
	}
	sort.Slice(sum.Streams, func(i, j int) bool {
		if sum.Streams[i].Lines != sum.Streams[j].Lines {
			return sum.Streams[i].Lines > sum.Streams[j].Lines
		}
		return sum.Streams[i].Labels < sum.Streams[j].Labels
	})
	if len(sum.Streams) > maxStreamGroups {
		sum.Streams = sum.Streams[:maxStreamGroups]
	}

	for _, key := range order {
		sum.Patterns = append(sum.Patterns, *groups[key])
	}
	sort.SliceStable(sum.Patterns, func(i, j int) bool {
		a, b := sum.Patterns[i], sum.Patterns[j]
		if levelRank(a.Level) != levelRank(b.Level) {
			return levelRank(a.Level) < levelRank(b.Level)
		}
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.last.After(b.last)
	})
	sum.PatternsTotal = len(sum.Patterns)
	if len(sum.Patterns) > maxLogPatterns {
		sum.Patterns = sum.Patterns[:maxLogPatterns]
	}

	single := len(streams) == 1
	for i, l := range lines {
		if i == maxRecentLines {
			break
		}
		r := recentLine{Time: format(l.Time), Line: truncateRunes(l.Line, maxLogLineRunes)}
		if !single {
			r.Stream = l.Stream
		}
		sum.Recent = append(sum.Recent, r)
	}
	return sum
}

// cleanLogLine 去掉不可打印字节并打码，返回打码的处数。
func cleanLogLine(line string) (string, int) {
	line = strings.TrimRight(textclean.Printable(line), "\r\n")
	return sensitive.MaskSecrets(line)
}

// describeLogSummary 是给人看的一句话摘要。
func describeLogSummary(s logSummary, limited bool, limit int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "共 %d 行", s.Lines)
	if limited {
		fmt.Fprintf(&b, "（只取了最近的 %d 行）", limit)
	}
	fmt.Fprintf(&b, "，错误 %d 行、警告 %d 行，归成 %d 种", s.Levels["error"], s.Levels["warn"], s.PatternsTotal)
	if len(s.Patterns) > 0 {
		top := s.Patterns[0]
		fmt.Fprintf(&b, "；排在最前的是「%s」%d 次（%s 至 %s）", truncateRunes(top.Example, 80), top.Count, top.First, top.Last)
	}
	return b.String()
}

// describeLogDetail 是来源详情：模型看到的模式和最近原文，人可以逐条核对。
func describeLogDetail(s logSummary, limited bool, limit int) string {
	var b strings.Builder
	b.WriteString(describeLogSummary(s, limited, limit))
	b.WriteString("\n")
	if len(s.Streams) > 1 {
		b.WriteString("\n日志流：\n")
		for _, st := range s.Streams {
			fmt.Fprintf(&b, "%s：%d 行\n", st.Labels, st.Lines)
		}
	}
	b.WriteString("\n相似的行归在一起（次数，级别，时间段，最新一行）：\n")
	for _, p := range s.Patterns {
		level := map[string]string{"error": "错误", "warn": "警告"}[p.Level]
		if level == "" {
			level = "其它"
		}
		fmt.Fprintf(&b, "×%d %s %s 至 %s：%s\n", p.Count, level, p.First, p.Last, p.Example)
	}
	if s.PatternsTotal > len(s.Patterns) {
		fmt.Fprintf(&b, "（共 %d 种，只列出前 %d 种）\n", s.PatternsTotal, len(s.Patterns))
	}
	b.WriteString("\n最近的日志：\n")
	for _, r := range s.Recent {
		if r.Stream != "" {
			fmt.Fprintf(&b, "%s %s %s\n", r.Time, r.Stream, r.Line)
		} else {
			fmt.Fprintf(&b, "%s %s\n", r.Time, r.Line)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// truncateRunes 把文字截到 n 个字符，超出的用“…”表示。
func truncateRunes(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	return string(runes[:n]) + "…"
}
