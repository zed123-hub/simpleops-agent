package evidence

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// SourceReport 是附在答复底部的“来源”区域，全部由程序根据真实证据生成。
type SourceReport struct {
	// Items 是本轮实际产生的全部证据，按编号排列。
	Items []Evidence `json:"items"`
	// Unknown 为 true 表示本轮一条证据都没有，答复内容未经任何查询核实。
	Unknown bool `json:"unknown"`
	// UnknownCitations 是答复里引用了、但本轮并不存在的编号（例如模型写了 [E9]）。
	UnknownCitations []string `json:"unknown_citations,omitempty"`
	// Cited 是答复里引用了、本轮也确实存在的编号，按第一次出现的顺序。
	// 页面据此把没引用的证据标出来（没有这个字段的旧答复，页面当作全部引用了）。
	Cited []string `json:"cited"`
	// Note 是给人看的一句提示。
	Note string `json:"note,omitempty"`
	// KnowledgeUnchecked 为 true 表示答复说了“知识库里没有”，但本轮并没有检索知识库。
	// 页面在答复下面提示“这个结论没查知识库”，给“查知识库再答”按钮，点了才再问一次。
	KnowledgeUnchecked bool `json:"knowledge_unchecked,omitempty"`
	// Truncated 为 true 表示答复写到了模型一次能输出的长度上限，后面没写完。页面给“接着写”按钮。
	Truncated bool `json:"truncated,omitempty"`
	// Skills 是本轮用到的技能（运维人员写的排查步骤）。技能是“怎么查”的思路，不是事实来源，
	// 所以单独列出、不占 E 编号；只用了技能而没有任何查询时，来源仍然是“未知”。
	Skills []SkillUse `json:"skills,omitempty"`
	// Tools 是接的 MCP 工具多、只给模型一份目录时（rc.12 按需带工具说明），本轮带了完整说明的工具：
	// 开头预选的（为什么选它）和查的过程中模型自己加载的。和技能一样不是事实来源，单独列出。没启用目录时为空。
	Tools []ToolUse `json:"tools,omitempty"`
	// Memories 是答复里用 [M编号] 引用了的提问人的个人记忆（chat/usermemory.go 核对过是他自己现在还算数的）。
	// 记忆是他说过的线索，不是证据：不占 E 编号，只引用记忆、没查任何东西时来源仍然是“未知”。
	Memories []MemoryUse `json:"memories,omitempty"`
}

// MemoryUse 是答复引用的一条个人记忆，存的是答复那一刻的内容。
type MemoryUse struct {
	ID      uint   `json:"id"`
	Kind    string `json:"kind"`
	Content string `json:"content"`
}

// 工具是怎么带上的（ToolUse.How）。
const (
	ToolFromSkill   = "skill"   // 技能正文里提到的
	ToolFromLearned = "learned" // 按过去同类调查学到的（toolhabit 包）
	ToolFromLoaded  = "loaded"  // 查的过程中模型从目录里加载的
)

// ToolUse 是本轮带了完整说明的一个工具。
type ToolUse struct {
	Name  string `json:"name"`          // 交给模型的工具名，例如 mcp_k8s__pods_get
	Label string `json:"label"`         // 显示名，例如“Kubernetes：pods_get”
	How   string `json:"how"`           // 取值见上面的 ToolFrom* 常量
	Why   string `json:"why,omitempty"` // 补充说明，例如“技能「Pod 反复重启」”“同类告警的调查引用过 3 次”
}

// 技能的来历（SkillUse.How）。
const (
	SkillFromFolder       = "folder"       // 会话所在文件夹的默认技能
	SkillFromConversation = "conversation" // 在这个会话里指定的技能
	SkillFromAuto         = "auto"         // Agent 按适用场景自己加载的技能
)

// SkillUse 是本轮用到的一个技能。
type SkillUse struct {
	ID          uint   `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// How 是技能怎么来的，取值见上面的 SkillFrom* 常量。
	How string `json:"how"`
	// From 是补充说明，例如文件夹名。
	From string `json:"from,omitempty"`
	// Version 是用的是技能的第几版（旧答复没有，为 0）。
	Version int `json:"version,omitempty"`
}

// SkillHowText 把技能的来历翻译成中文。
func SkillHowText(s SkillUse) string {
	switch s.How {
	case SkillFromFolder:
		if s.From != "" {
			return "文件夹「" + s.From + "」默认"
		}
		return "文件夹默认"
	case SkillFromConversation:
		return "本会话指定"
	case SkillFromAuto:
		return "按适用场景自动加载"
	default:
		return s.How
	}
}

// citationPattern 匹配答复里的引用标记，例如 [E1]、[E12]。
var citationPattern = regexp.MustCompile(`\[(E\d+)\]`)

// BuildReport 根据本轮证据和答复正文生成来源区域。
func BuildReport(items []Evidence, answer string) SourceReport {
	report := SourceReport{Items: items, Cited: []string{}}

	existing := map[string]bool{}
	for _, item := range items {
		existing[item.ID] = true
	}
	seen := map[string]bool{}
	for _, match := range citationPattern.FindAllStringSubmatch(answer, -1) {
		id := match[1]
		if seen[id] {
			continue
		}
		seen[id] = true
		if existing[id] {
			report.Cited = append(report.Cited, id)
		} else {
			report.UnknownCitations = append(report.UnknownCitations, id)
		}
	}

	// 本轮用到的数据：模型本轮自己查的，加上沿用之前的（或旧版自动检索的）、答复里也引用了的。
	// 带过来但答复没用上的不算（答复是凭模型自己的知识写的）。
	checked := 0
	for _, item := range items {
		if !item.carried() || seen[item.ID] {
			checked++
		}
	}
	switch {
	case len(items) == 0:
		report.Unknown = true
		report.Note = "未知：本轮没有查询任何数据源，以上内容来自模型自身知识，未经现场核实。"
	case checked == 0:
		report.Unknown = true
		report.Note = "未知：答复没有引用任何查询结果，以上内容来自模型自身知识，未经现场核实。"
	}
	if len(report.UnknownCitations) > 0 {
		warning := fmt.Sprintf("答复中引用的 %s 在本轮查询中不存在，相关内容来源未知。",
			strings.Join(report.UnknownCitations, "、"))
		report.Note = strings.TrimSpace(report.Note + " " + warning)
	}
	return report
}

// carried：不是本轮模型自己查的，而是带过来的（沿用前几轮的，或早先自动检索的）。
func (e Evidence) carried() bool { return e.Reused || e.Auto }

// Markdown 把来源区域渲染成 Markdown 文本。
// 网页有自己的渲染方式；这个方法给命令行、日志、邮件等纯文本场景使用。
func (r SourceReport) Markdown(loc *time.Location) string {
	var b strings.Builder
	b.WriteString("---\n**来源**\n\n")

	if r.Unknown {
		b.WriteString("- 未知（" + r.Note + "）\n")
		r.writeSkillsMarkdown(&b)
		return b.String()
	}

	cited := map[string]bool{}
	for _, id := range r.Cited {
		cited[id] = true
	}
	for _, item := range r.Items {
		if item.carried() && !cited[item.ID] { // 沿用之前的、答复没用上的，纯文本里不列
			continue
		}
		fmt.Fprintf(&b, "- **[%s]** %s ｜ %s ｜ 查询时间 %s",
			item.ID, item.Title, statusText(item.Status), item.QueriedAt.In(loc).Format("2006-01-02 15:04:05"))
		if item.RangeStart != nil && item.RangeEnd != nil {
			fmt.Fprintf(&b, " ｜ 数据时段 %s ~ %s",
				item.RangeStart.In(loc).Format("01-02 15:04"), item.RangeEnd.In(loc).Format("01-02 15:04"))
		}
		if item.Link != "" {
			fmt.Fprintf(&b, " ｜ [%s](%s)", linkLabel(item), item.Link)
		}
		if item.Error != "" {
			fmt.Fprintf(&b, " ｜ 原因：%s", item.Error)
		}
		b.WriteString("\n")
	}
	if r.Note != "" {
		b.WriteString("\n> " + r.Note + "\n")
	}
	r.writeSkillsMarkdown(&b)
	return b.String()
}

// writeSkillsMarkdown 在来源后面列出用到的技能。
func (r SourceReport) writeSkillsMarkdown(b *strings.Builder) {
	if len(r.Skills) == 0 {
		return
	}
	b.WriteString("\n**用到的技能**\n\n")
	for _, s := range r.Skills {
		fmt.Fprintf(b, "- %s（%s）\n", s.Name, SkillHowText(s))
	}
}

// statusText 把状态翻译成中文。
func statusText(status Status) string {
	switch status {
	case StatusOK:
		return "成功"
	case StatusEmpty:
		return "无数据"
	case StatusError:
		return "查询失败"
	case StatusDenied:
		return "已拒绝执行"
	default:
		return "未知状态"
	}
}

// linkLabel 返回链接的显示文字。
func linkLabel(item Evidence) string {
	if item.LinkLabel != "" {
		return item.LinkLabel
	}
	return "打开"
}
