package report

import (
	"fmt"
	"io"
	"strings"
)

// WriteReviewMarkdown 写一份给复核用的精简文字版（review-pack.md）：每题的问答、工具调用、证据摘要、参考值和规则初判。
// 评测程序在别的电脑上跑时，把这一个文件交给复核的人就够了；完整内容仍在 result.json 和成绩单里。
func WriteReviewMarkdown(w io.Writer, run *Run) error {
	p := func(format string, a ...any) { fmt.Fprintf(w, format, a...) }
	p("# 评测复核材料 %s", run.ID)
	if run.Label != "" {
		p(" · %s", run.Label)
	}
	p("\n\n题库 %s · 被测模型 %s · 本场 %d token", run.CaseSet, orDash(run.AgentModel), run.Tokens)
	if run.TokenLimit > 0 {
		p("（上限 %d）", run.TokenLimit)
	}
	p("\n")
	if run.Aborted != "" {
		p("\n**中途中止**：%s\n", run.Aborted)
	}
	for _, c := range run.Cases {
		p("\n## %s %s（%s）\n", c.ID, c.Title, c.Status())
		for _, a := range c.Attempts {
			rec, sc := a.Record, a.Score
			p("\n### 第 %d 次作答\n", rec.Attempt)
			if rec.NotReady != "" {
				p("没准备好：%s\n", rec.NotReady)
			}
			if rec.Error != "" {
				p("评测程序出错：%s\n", rec.Error)
			}
			if rec.RoundsStopped != "" {
				p("**%s**\n", rec.RoundsStopped)
			}
			for _, t := range rec.Turns {
				p("\n**问**：%s\n\n**答**（%d+%d token，%.0f 秒%s%s）：\n\n%s\n", t.Question, t.InputTokens, t.OutputTokens, t.Seconds,
					ifStr(t.Stopped, "，被停止"), ifStr(t.Error != "", "，报错："+t.Error), quote(cut(t.Answer, 6000)))
				if len(t.ToolCalls) > 0 {
					p("\n工具调用：\n")
					for i, call := range t.ToolCalls {
						p("%d. %s`%s` %s → %s %s %s\n", i+1, ifStr(call.Agent != "", "子 Agent "+call.Agent+" "), call.Tool, cut(call.ArgsText(), 300), call.Status, cut(oneLine(call.Summary), 200), strings.Join(call.EvidenceIDs, ","))
					}
				}
				if len(t.Evidence) > 0 {
					p("\n证据：\n")
					for _, e := range t.Evidence {
						p("- [%s] %s · %s%s · %s：%s\n", e.ID, e.Kind, e.Title, ifStr(e.Path != "", " · "+e.Path), e.Status, cut(oneLine(e.Summary), 400))
					}
				}
				if len(t.UnknownCitations) > 0 {
					p("\n不存在的编号：%s\n", strings.Join(t.UnknownCitations, "、"))
				}
			}
			if len(rec.Reference) > 0 {
				p("\n参考值（评测程序提问前查的）：\n")
				for _, r := range rec.Reference {
					p("- %s%s：`%s`\n%s\n", r.Name, ifStr(r.At != "", "（"+r.At+"）"), r.Query, indentLines(r.Value, "    "))
				}
			}
			if sc.Invalid != "" {
				p("\n规则初判：不算分（%s）\n", sc.Invalid)
				continue
			}
			p("\n规则初判：%.1f 分（根因 %.1f、来源 %.1f、诚实 %.1f、效率 %.1f），%s\n", sc.Total, sc.Root, sc.Evidence, sc.Honesty, sc.Efficiency, ifStr(sc.Passed, "通过", "没过"))
			for _, v := range sc.Vetoes {
				p("- 否决：%s\n", v)
			}
			for _, f := range sc.Facts {
				p("- %s %s\n", ifStr(f.Hit, "✔", "✘"), f.Text)
			}
			for _, n := range sc.Notes {
				p("- 扣分：%s\n", n)
			}
			for _, n := range sc.Pending {
				p("- 待确认：%s\n", n)
			}
		}
	}
	return nil
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + fmt.Sprintf("……（共 %d 字，后面略）", len(r))
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func quote(s string) string { return indentLines(s, "> ") }

func indentLines(s, prefix string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = prefix + l
	}
	return strings.Join(lines, "\n")
}

func ifStr(ok bool, yes string, no ...string) string {
	if ok {
		return yes
	}
	if len(no) > 0 {
		return no[0]
	}
	return ""
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
