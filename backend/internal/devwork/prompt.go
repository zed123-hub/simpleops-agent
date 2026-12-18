package devwork

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// 本文件拼给 Agent 的说明（作为一次提问发进新会话）。
//
// 每次起草只带这几样，不带整段对话历史（省 token，也免得上一轮的错误被带下去）：
//   - 开发单：需求说明、目标平台、技术范围；
//   - 组织约束（constraints.go）：项目通用和本环境的全局要求，必须遵守，冲突时要明说；
//   - 前面已经定稿的阶段（全文，太长时截断）；
//   - 范本里这个阶段的文档（只参考结构、章节和写法，具体值不照抄）；
//   - 这个阶段要写什么：章节提示（按技术范围加上网络、Kubernetes、Terraform、Ansible 等章节）；
//   - 阶段合并到已有的开发资料时：那篇文档的现状（在它上面改，输出完整文档，没涉及的原样保留）；
//   - 按意见修改时：当前版本全文和修改意见（不再带范本，当前版本已经是范本的结构）。
//
// 环境的实际情况（主机名、版本、现有配置）让 Agent 用只读工具自己查，查到的标来源编号。

// 各部分的长度上限（按字符数）。超过时截断并注明，避免一次提问把模型的上下文撑满。
const (
	maxTemplateChars   = 12000 // 每篇范本
	maxTemplatesChars  = 30000 // 范本合计
	maxPriorStageChars = 20000 // 每个已定稿阶段
	maxPriorChars      = 50000 // 已定稿阶段合计
	maxCurrentChars    = 40000 // 按意见修改时的当前版本
	maxConstraintChars = 24000 // 组织约束（两份合计）
)

// templateDoc 是一篇范本（从知识库读出来的）。
type templateDoc struct {
	ID      uint
	Title   string
	Path    string
	Content string
}

// priorStage 是一个已经定稿的阶段。
type priorStage struct {
	Seq     int
	Name    string
	Version int
	Content string
}

// promptInput 是拼一次提问需要的全部材料。
type promptInput struct {
	Work        *Work
	Stage       *Stage
	StageCount  int
	Mode        string // GenDraft / GenRevise
	Instruction string // 起草时的补充要求，或修改意见
	Templates   []templateDoc
	Prior       []priorStage
	Current     string // 按意见修改时的当前版本
	CurrentVer  int
	Constraints string // 组织约束（合在一起的说明和规则，没有时为空）
	// TargetPath 是定稿后合并到的开发资料，例如“开发资料/01-概要设计/网络概要设计”（没有类别的旧开发单为空）
	TargetPath string
	// Base 是要合并到的那篇文档的现状（起草时读的，见 generate.go 的 baseContent），BaseVersion 是它的版本号；
	// HasBase 表示阶段合并到已有文档（按意见修改时没有 Base，但参数表里的“现状”出处照样认）
	Base        string
	BaseVersion int
	HasBase     bool
}

// buildPrompt 拼出发给 Agent 的提问（prompts/devwork/prompt.tmpl，章节提示和规则见同目录的 stage-guide.tmpl、rules.tmpl）。
// 这里只准备材料：截断太长的部分、按技术范围和阶段类型算出要用的提示。
func buildPrompt(in promptInput) string {
	w, st := in.Work, in.Stage
	revise := in.Mode == GenRevise
	data := promptData{
		Revise: revise, WorkID: w.ID, WorkName: w.Name, Seq: st.Seq, StageCount: in.StageCount, StageName: st.Name,
		Params: st.Kind == KindParams, TargetPath: in.TargetPath, CurrentVer: in.CurrentVer,
		Requirement: strings.TrimSpace(w.Requirement), Platform: w.Platform,
		HasFocus: len(w.Focus) > 0, FocusLabels: focusLabels(w.Focus), FocusOn: map[string]bool{},
		Instruction: strings.TrimSpace(in.Instruction),
		Role:        stageRole(st), Categories: paramCategories(w.Focus),
		HasBase: in.HasBase, Constrained: in.Constraints != "",
	}
	for _, f := range FocusOptions {
		data.FocusOn[f.ID] = false
	}
	for _, f := range w.Focus {
		data.FocusOn[f] = true
	}
	if in.Constraints != "" {
		data.Constraints = truncate(in.Constraints, maxConstraintChars)
	}
	if revise {
		data.Current = truncate(in.Current, maxCurrentChars)
	} else {
		if in.Base != "" {
			data.Base, data.BaseVersion = truncate(in.Base, maxBaseChars), in.BaseVersion
		}
		budget := maxTemplatesChars
		for _, t := range in.Templates {
			label := t.Title
			if t.Path != "" {
				label = t.Path
			}
			limit := min(maxTemplateChars, budget)
			data.Templates = append(data.Templates, templateText{Label: label, ID: t.ID, Content: truncate(t.Content, limit)})
			budget -= min(utf8.RuneCountInString(t.Content), limit)
			if budget <= 0 {
				data.TemplatesCut = true
				break
			}
		}
		data.GuideFromTemplate = len(in.Templates) > 0 && in.Base == ""
	}
	budget := maxPriorChars
	for _, p := range in.Prior {
		limit := min(maxPriorStageChars, budget)
		data.Prior = append(data.Prior, priorText{Seq: p.Seq, Name: p.Name, Version: p.Version, Content: truncate(p.Content, limit)})
		budget -= min(utf8.RuneCountInString(p.Content), limit)
		if budget <= 0 {
			data.PriorCut = true
			break
		}
	}
	for _, p := range in.Prior {
		data.PriorSeqs = append(data.PriorSeqs, p.Seq)
	}
	return prompts.Render("devwork/prompt.tmpl", data)
}

// promptData 是填进提问模板的数据。
type promptData struct {
	Revise                bool // 按意见修改（否则是起草）
	WorkID                uint
	WorkName              string
	Seq, StageCount       int
	StageName             string
	Params                bool   // 这个阶段是参数表
	TargetPath            string // 定稿后合并到的开发资料
	CurrentVer            int
	Requirement, Platform string
	HasFocus              bool
	FocusLabels           []string        // 技术范围的名字
	FocusOn               map[string]bool // 技术范围（FocusNetwork 等）选没选，章节提示按它加章节
	Constraints           string          // 组织约束（已截断），没有为空
	Instruction           string          // 起草时的补充要求，或修改意见
	Current               string          // 按意见修改时的当前版本（已截断）
	Prior                 []priorText
	PriorCut              bool   // 已定稿的阶段太长，后面的没附上
	PriorSeqs             []int  // 全部已定稿阶段的序号（规则里列出“阶段N”）
	Base                  string // 要合并到的那篇文档的现状（已截断，只在起草时有）
	BaseVersion           int
	HasBase               bool // 阶段合并到已有文档：参数表的出处多认一种“现状”
	Templates             []templateText
	TemplatesCut          bool
	GuideFromTemplate     bool     // 章节以范本为准，提示只用来查漏
	Role                  string   // outline / detail / params / doc，见 stageRole
	Categories            []string // 参数表建议的分类
	Constrained           bool
}

type priorText struct {
	Seq     int
	Name    string
	Version int
	Content string
}

type templateText struct {
	Label   string
	ID      uint
	Content string
}

// kindNoun 是阶段类型的叫法（参数表 / 文档）。
func kindNoun(kind string) string {
	if kind == KindParams {
		return "参数表"
	}
	return "文档"
}

// stageRole 按阶段类型和名字判断是概要、详细、参数表还是别的文档。
func stageRole(st *Stage) string {
	switch {
	case st.Kind == KindParams:
		return "params"
	case strings.Contains(st.Name, "概要") || strings.Contains(st.Name, "基本设计") || strings.Contains(st.Name, "总体") ||
		strings.Contains(strings.ToLower(st.Name), "outline"):
		return "outline"
	case strings.Contains(st.Name, "详细") || strings.Contains(strings.ToLower(st.Name), "detail"):
		return "detail"
	}
	return "doc"
}

// paramCategories 是参数表建议的分类（按技术范围）。
func paramCategories(focus []string) []string {
	cats := []string{}
	add := map[string]string{
		FocusNetwork: "网络", FocusKubernetes: "Kubernetes", FocusTerraform: "Terraform", FocusAnsible: "Ansible",
		FocusCloud: "云资源", FocusMonitoring: "监控",
	}
	for _, f := range FocusOptions {
		for _, x := range focus {
			if x == f.ID {
				cats = append(cats, add[f.ID])
			}
		}
	}
	return append(cats, "主机", "中间件和应用", "账号和凭据（只写引用名）")
}

// focusLabels 把技术范围的标识换成名字。
func focusLabels(focus []string) []string {
	var out []string
	for _, f := range FocusOptions {
		for _, x := range focus {
			if x == f.ID {
				out = append(out, f.Label)
			}
		}
	}
	return out
}

// truncate 把文字截到 limit 个字符以内，截断时注明。
func truncate(s string, limit int) string {
	s = strings.TrimSpace(s)
	if limit <= 0 {
		return "（太长，没有附上）"
	}
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	r := []rune(s)
	return string(r[:limit]) + fmt.Sprintf("\n\n（后面还有 %d 个字，太长没有附上）", len(r)-limit)
}
