package agent

import (
	"fmt"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// 本文件是“到上限以后怎么续上”（设计第 2 步之后用户追加的要求）：到了 token 或步数上限停下时，
// 把这一轮已经查到的东西存成一个检查点；上限调高后人点“接着查”，下一轮从检查点接着走，不重查。
//
//   - 查过的每次查询（工具名、参数、原始结果）：下一轮同样的查询直接拿上次的结果（共用查询缓存预先放好），
//     不再真的执行，也不再占工具的时间；
//   - 子 Agent 交的报告、计划、阶段性答复：写进主管的系统提示词，主管知道查到哪了、还差什么；
//   - 证据编号不变：对话服务把上次的证据原样放回本轮的证据登记（chat 包），E1、E2 还是指同一条。
//
// 检查点由对话服务存在那条阶段性答复上（chat 包），人点“接着查”时取出来放进 TurnInput.Resume。

// Checkpoint 是到上限停下时存下的进度。
type Checkpoint struct {
	// Question 是当初的问题；Reason 是停下的原因（例如“token 上限（3 万）”）。
	Question string `json:"question"`
	Reason   string `json:"reason"`
	// Records 是查过的每次查询（主管和子 Agent 的都有）。
	Records []CheckpointRecord `json:"records,omitempty"`
	// Reports 是子 Agent 交的报告（没交的写半截记录）。
	Reports []CheckpointReport `json:"reports,omitempty"`
	Plan    []PlanItem         `json:"plan,omitempty"`
	// Draft 是阶段性答复（续查时主管在它的基础上接着写）。
	Draft string `json:"draft,omitempty"`
	// At 是停下的时间。续查时告诉主管上一轮是什么时候查的：隔得久了，上一轮的“现在”已经不是现在。
	At time.Time `json:"at,omitzero"`
}

// CheckpointRecord 是一次查询的原始结果。
type CheckpointRecord struct {
	Tool      string `json:"tool"`
	Label     string `json:"label,omitempty"`
	Arguments string `json:"arguments"`
	Content   string `json:"content"`
}

// CheckpointReport 是一个子 Agent 的报告。
type CheckpointReport struct {
	Title  string `json:"title"`
	Status string `json:"status"`
	Report string `json:"report"`
}

// 写进提示词的部分各留多少字：报告和阶段性答复是查到的要点，太长挤占额度；查询结果本身不写，重新调用时从缓存拿。
const (
	resumeDraftRunes  = 4000
	resumeReportRunes = 800
	resumeQueryRunes  = 160
	resumeMaxQueries  = 40
	// resumeMaxReports：只写最后这么多个子 Agent 的报告。有人看着时子 Agent 不限批数，一轮可能派几十个；
	// 取 12 是没人看着时一轮最多能派的个数（maxDispatchRounds × MaxMaxRunning）
	resumeMaxReports = maxDispatchRounds * MaxMaxRunning
)

// prompt 是续查时加在主管系统提示词后面的一节；c 为 nil（不是续查）时返回空。
func (c *Checkpoint) prompt() string {
	if c == nil {
		return ""
	}
	var queries []string
	for i, r := range c.Records {
		if i >= resumeMaxQueries {
			queries = append(queries, fmt.Sprintf("……（还有 %d 次）", len(c.Records)-resumeMaxQueries))
			break
		}
		name := r.Label
		if name == "" {
			name = r.Tool
		}
		queries = append(queries, "- "+agentLine(name)+" "+truncateRunes(agentLine(r.Arguments), resumeQueryRunes))
	}
	var reports []string
	shown := c.Reports
	if skip := len(shown) - resumeMaxReports; skip > 0 {
		reports = append(reports, fmt.Sprintf("……（更早的 %d 个子 Agent 的报告不列了）", skip))
		shown = shown[skip:]
	}
	for _, r := range shown {
		reports = append(reports, fmt.Sprintf("- 「%s」（%s）：%s", agentText(r.Title), agentText(r.Status),
			truncateRunes(agentText(r.Report), resumeReportRunes)))
	}
	var plan []string
	for _, p := range c.Plan {
		plan = append(plan, fmt.Sprintf("- [%s] %s", agentText(p.Status), agentLine(p.Text)))
	}
	when, ago := "", ""
	if !c.At.IsZero() {
		when = c.At.Format("01-02 15:04")
		if d := time.Since(c.At); d >= time.Hour {
			ago = formatAgo(d)
		}
	}
	return "\n\n" + prompts.Render("agent/resume.tmpl", map[string]any{
		"When": when, "Ago": ago, "Reason": c.Reason, "Queries": strings.Join(queries, "\n"), "Reports": strings.Join(reports, "\n"),
		"Plan": strings.Join(plan, "\n"), "Draft": truncateRunes(agentText(stripPartialNotice(c.Draft)), resumeDraftRunes),
	})
}

// formatAgo 把“过了多久”写成给模型看的话（至少 1 小时才写）。
func formatAgo(d time.Duration) string {
	if d < 48*time.Hour {
		return fmt.Sprintf("约 %d 小时前", int(d.Hours()))
	}
	return fmt.Sprintf("约 %d 天前", int(d.Hours()/24))
}

// stripPartialNotice 去掉阶段性答复开头给人看的“已达到……”说明，只留正文。
func stripPartialNotice(draft string) string {
	if strings.HasPrefix(draft, PartialPrefix) {
		if i := strings.Index(draft, "\n\n"); i >= 0 {
			return strings.TrimSpace(draft[i+2:])
		}
	}
	return strings.TrimSpace(draft)
}

// resumeNote 是续查时缓存命中的说明（运行记录里看得到）。
const resumeNote = "上一轮已经查过，直接用上一轮的结果（续查，不重查）"

// seedResume 把检查点里查过的结果放进共用查询缓存：续查时同样的查询直接拿上次的结果。
func (c *collabSetup) seedResume(cp *Checkpoint) {
	if cp == nil || c.cache == nil {
		return
	}
	for _, r := range cp.Records {
		if r.Tool != "" {
			c.cache.seed(r.Tool, r.Arguments, r.Content, resumeNote)
		}
	}
}

// buildCheckpoint 在到上限停下时存进度：主管和子 Agent 查到的、子 Agent 的报告、计划和阶段性答复。
func buildCheckpoint(question, reason string, records []toolRecord, tm *team, d *desk, draft string) *Checkpoint {
	cp := &Checkpoint{Question: question, Reason: reason, Draft: draft, At: time.Now()}
	seen := map[string]bool{}
	for _, r := range records {
		if r.tool == "" { // 子 Agent 的报告也混在 records 里（team.records），下面单独存
			continue
		}
		key := r.tool + "\x00" + canonicalArguments(r.arguments)
		if seen[key] { // 续查时缓存命中的查询又记了一次，只留一份
			continue
		}
		seen[key] = true
		cp.Records = append(cp.Records, CheckpointRecord{Tool: r.tool, Label: r.label, Arguments: r.arguments, Content: r.content})
	}
	if tm != nil {
		cp.Reports = tm.reports()
	}
	if d != nil {
		cp.Plan = d.planItems()
	}
	return cp
}

// records 把检查点里的查询还原成本轮的查询记录（续查时再到上限，阶段性答复和新的检查点都算上上一轮查到的）。
func (c *Checkpoint) records() []toolRecord {
	if c == nil {
		return nil
	}
	out := make([]toolRecord, 0, len(c.Records))
	for _, r := range c.Records {
		out = append(out, toolRecord{tool: r.Tool, label: r.Label, arguments: r.Arguments, content: r.Content})
	}
	return out
}
