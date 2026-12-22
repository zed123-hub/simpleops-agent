package report

import (
	"fmt"
	"sort"
)

// Summary 是成绩单首屏的几个数。
type Summary struct {
	Total       int     `json:"total"`        // 有效题数（不含无效）
	Invalid     int     `json:"invalid"`      // 无效题数
	Vetoes      int     `json:"vetoes"`       // 否决题数，必须为 0 才能发版
	Passed      int     `json:"passed"`       // 通过（含不稳定）
	Flaky       int     `json:"flaky"`        // 其中不稳定的
	PassRate    float64 `json:"pass_rate"`    // 通过 ÷ 有效题数
	AvgScore    float64 `json:"avg_score"`    // 平均总分（复核改过的分数优先，否决算 0）
	RootRate    float64 `json:"root_rate"`    // A、B、C 类里根因拿满分的比例
	SourceRate  float64 `json:"source_rate"`  // 证据与来源 ≥ 20 分的比例
	AvgTools    float64 `json:"avg_tools"`    // 平均工具调用次数
	AvgTokens   float64 `json:"avg_tokens"`   // 平均 token
	AvgSeconds  float64 `json:"avg_seconds"`  // 平均耗时
	ReviewCount int     `json:"review_count"` // 待人工复核的题数（含抽查）
}

// Summarize 汇总一场。
func Summarize(r *Run) Summary {
	var s Summary
	var rootN, rootFull, srcFull int
	var total, tools, tokens, secs float64
	for _, c := range r.Cases {
		st := c.Status()
		if st == StatusInvalid {
			s.Invalid++
			continue
		}
		s.Total++
		switch st {
		case StatusVeto:
			s.Vetoes++
		case StatusPass:
			s.Passed++
		case StatusFlaky:
			s.Passed++
			s.Flaky++
		}
		f := c.Final()
		if f == nil {
			continue
		}
		if c.Category == "A" || c.Category == "B" || c.Category == "C" {
			rootN++
			if f.Root >= 40 {
				rootFull++
			}
		}
		if f.Evidence >= 20 {
			srcFull++
		}
		total += f.Total
		tools += float64(f.Usage.ToolCalls)
		tokens += float64(f.Usage.Tokens)
		secs += f.Usage.Seconds
		if c.NeedsReview() {
			s.ReviewCount++
		}
	}
	s.ReviewCount += len(SampleForReview(r))
	if s.Total > 0 {
		n := float64(s.Total)
		s.PassRate = float64(s.Passed) / n
		s.AvgScore = total / n
		s.SourceRate = float64(srcFull) / n
		s.AvgTools, s.AvgTokens, s.AvgSeconds = tools/n, tokens/n, secs/n
	}
	if rootN > 0 {
		s.RootRate = float64(rootFull) / float64(rootN)
	}
	return s
}

// CategoryRow 是“按类别”表的一行。
type CategoryRow struct {
	Name   string
	Total  int
	Passed int
	Vetoes int
}

// ByCategory 按类别统计。
func ByCategory(r *Run) []CategoryRow {
	rows := map[string]*CategoryRow{}
	for _, c := range r.Cases {
		row := rows[c.Category]
		if row == nil {
			row = &CategoryRow{Name: CategoryName(c.Category)}
			rows[c.Category] = row
		}
		switch c.Status() {
		case StatusInvalid:
			continue
		case StatusVeto:
			row.Vetoes++
		}
		row.Total++
		if c.Passed() {
			row.Passed++
		}
	}
	var keys []string
	for k := range rows {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []CategoryRow
	for _, k := range keys {
		out = append(out, *rows[k])
	}
	return out
}

// Change 是一题和上一场相比的变化。
type Change struct {
	ID, Before, After string
	Regressed         bool // 上一场通过、这一场失败或否决：算退步，必须看过原因才能发版
}

// Compare 和上一场对比。只比两场都有的题；题库版本不同时调用方在首屏写明。
func Compare(prev, cur *Run) (changes []Change, onlyPrev, onlyCur []string) {
	before := map[string]*Case{}
	for _, c := range prev.Cases {
		before[c.ID] = c
	}
	seen := map[string]bool{}
	for _, c := range cur.Cases {
		seen[c.ID] = true
		p, ok := before[c.ID]
		if !ok {
			onlyCur = append(onlyCur, c.ID)
			continue
		}
		b, a := p.Status(), c.Status()
		if b == a {
			continue
		}
		changes = append(changes, Change{ID: c.ID, Before: b, After: a,
			Regressed: p.Passed() && (a == StatusFail || a == StatusVeto)})
	}
	for _, c := range prev.Cases {
		if !seen[c.ID] {
			onlyPrev = append(onlyPrev, c.ID)
		}
	}
	return changes, onlyPrev, onlyCur
}

// MaxScoreDrop 是平均分最多能比上一场低多少（质量流程定的“不低于基线 5 分”）。
const MaxScoreDrop = 5.0

// Gate 是发版门槛的结论：能不能发、为什么。
func Gate(cur *Run, prev *Run) (ok bool, reasons []string) {
	s := Summarize(cur)
	if cur.Aborted != "" {
		reasons = append(reasons, "这场评测中途中止了："+cur.Aborted)
	}
	if s.Vetoes > 0 {
		reasons = append(reasons, "有一票否决的题，修好之前不能发版")
	}
	if prev != nil {
		changes, _, _ := Compare(prev, cur)
		for _, ch := range changes {
			if ch.Regressed {
				reasons = append(reasons, ch.ID+" 上一场通过、这一场"+ch.After+"，要先看过原因")
			}
		}
		ps := Summarize(prev)
		if ps.Passed-s.Passed >= 2 {
			reasons = append(reasons, "通过题数比上一场少了 2 题以上，先查原因")
		}
		if ps.AvgScore-s.AvgScore > MaxScoreDrop {
			reasons = append(reasons, fmt.Sprintf("平均分 %.1f，比上一场 %.1f 低了 %g 分以上，先查原因", s.AvgScore, ps.AvgScore, MaxScoreDrop))
		}
	}
	return len(reasons) == 0, reasons
}
