package devwork

import (
	"fmt"
	"strings"
	"unicode/utf8"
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

// buildPrompt 拼出发给 Agent 的提问。
func buildPrompt(in promptInput) string {
	var b strings.Builder
	w, st := in.Work, in.Stage
	action := "起草"
	if in.Mode == GenRevise {
		action = "修改"
	}
	fmt.Fprintf(&b, "【开发助手 · %s】开发单 #%d「%s」· 阶段 %d/%d「%s」\n\n", action, w.ID, w.Name, st.Seq, in.StageCount, st.Name)
	if in.Mode == GenRevise {
		fmt.Fprintf(&b, "你在协助运维团队编写交付资料。请按下面的修改意见修改「%s」的当前版本（v%d），输出修改后的**完整正文**（不是只输出改动的部分），没提到的地方保持原样。\n\n", st.Name, in.CurrentVer)
	} else {
		fmt.Fprintf(&b, "你在协助运维团队编写交付资料。这一次只写「%s」这一份%s，按下面的材料和要求输出完整正文。", st.Name, kindNoun(st.Kind))
		switch {
		case in.Base != "":
			fmt.Fprintf(&b, "定稿后它会成为开发资料「%s」的新版本，所以是在这篇文档的现状上改（见“现状”一节）。", in.TargetPath)
		case in.TargetPath != "":
			fmt.Fprintf(&b, "定稿后它会作为一篇新文档放进开发资料「%s」。", in.TargetPath)
		}
		b.WriteString("\n\n")
	}

	b.WriteString("## 开发需求\n\n")
	b.WriteString(strings.TrimSpace(w.Requirement))
	b.WriteString("\n\n")
	if w.Platform != "" || len(w.Focus) > 0 {
		b.WriteString("## 技术范围\n\n")
		if w.Platform != "" {
			fmt.Fprintf(&b, "- 目标平台：%s\n", w.Platform)
		}
		if len(w.Focus) > 0 {
			fmt.Fprintf(&b, "- 涉及：%s\n", strings.Join(focusLabels(w.Focus), "、"))
		}
		b.WriteString("\n")
	}
	if in.Constraints != "" {
		b.WriteString("## 组织约束（必须遵守）\n\n")
		b.WriteString("这是团队对所有开发单的统一要求。写的内容必须符合；需求、范本或环境现状和约束冲突时，按约束写，并明确指出冲突在哪里，不要悄悄违反。\n\n")
		b.WriteString(truncate(in.Constraints, maxConstraintChars))
		b.WriteString("\n\n")
	}

	if in.Mode == GenRevise {
		b.WriteString("## 修改意见\n\n")
		b.WriteString(strings.TrimSpace(in.Instruction))
		b.WriteString("\n\n")
		fmt.Fprintf(&b, "## 当前版本（v%d）\n\n", in.CurrentVer)
		b.WriteString(truncate(in.Current, maxCurrentChars))
		b.WriteString("\n\n")
	} else if strings.TrimSpace(in.Instruction) != "" {
		b.WriteString("## 这次的补充要求\n\n")
		b.WriteString(strings.TrimSpace(in.Instruction))
		b.WriteString("\n\n")
	}

	if len(in.Prior) > 0 {
		b.WriteString("## 前面已经定稿的阶段\n\n")
		b.WriteString("后面的内容必须和这些定稿一致；参数表里取自这些阶段的值，出处写“阶段N”。\n\n")
		budget := maxPriorChars
		for _, p := range in.Prior {
			fmt.Fprintf(&b, "### 阶段 %d「%s」（v%d，已定稿）\n\n", p.Seq, p.Name, p.Version)
			limit := min(maxPriorStageChars, budget)
			b.WriteString(truncate(p.Content, limit))
			b.WriteString("\n\n")
			budget -= min(utf8.RuneCountInString(p.Content), limit)
			if budget <= 0 {
				b.WriteString("（更早的阶段太长，后面的没有附上）\n\n")
				break
			}
		}
	}

	if in.Mode != GenRevise && in.Base != "" {
		fmt.Fprintf(&b, "## 现状：开发资料「%s」（知识库第 %d 版）\n\n", in.TargetPath, in.BaseVersion)
		b.WriteString("这篇文档记录的是项目现在的状态，这张开发单是在它上面做一次改动：\n\n")
		b.WriteString("- 只改这次需求涉及的部分；没涉及的章节、表格和措辞原样保留，不要重写、不要删减、不要调整顺序；\n")
		b.WriteString("- 输出修改后的**完整**文档（包括没改的部分），不要只写改动；\n")
		b.WriteString("- 现状里和需求、和你查到的环境实际情况矛盾的地方，按需求和查到的结果改。\n")
		if st.Kind == KindParams {
			b.WriteString("- 现状里已有的参数：值没变的整行照抄，出处写“现状”；这次改了值的，出处按规则写，说明里写上“原值：…”；新加的参数照常写出处。\n")
		}
		b.WriteString("\n")
		b.WriteString(truncate(in.Base, maxBaseChars))
		b.WriteString("\n\n")
	}

	if in.Mode != GenRevise && len(in.Templates) > 0 {
		b.WriteString("## 范本\n\n")
		b.WriteString("下面是以前完成的同类资料。**只参考它的结构、章节顺序、表格样式和写法**，里面的 IP、主机名、账号、阈值、名称等具体值一律不能照抄。")
		if in.Base != "" {
			b.WriteString("有现状时以现状的结构为准，范本只用来补现状里缺的内容。")
		}
		b.WriteString("\n\n")
		budget := maxTemplatesChars
		for _, t := range in.Templates {
			label := t.Title
			if t.Path != "" {
				label = t.Path
			}
			fmt.Fprintf(&b, "### 范本「%s」（知识库文档 #%d）\n\n", label, t.ID)
			limit := min(maxTemplateChars, budget)
			b.WriteString(truncate(t.Content, limit))
			b.WriteString("\n\n")
			budget -= min(utf8.RuneCountInString(t.Content), limit)
			if budget <= 0 {
				b.WriteString("（范本太长，后面的没有附上）\n\n")
				break
			}
		}
	}

	if in.Mode != GenRevise {
		fmt.Fprintf(&b, "## 「%s」要写的内容\n\n", st.Name)
		if in.Base != "" {
			b.WriteString("以现状的章节结构为准；下面列的是这类资料通常要覆盖的内容，只用来查漏：这次需求涉及、现状里又没有的，补在合适的位置。\n\n")
		}
		b.WriteString(stageGuide(st, w.Focus, len(in.Templates) > 0 && in.Base == ""))
		b.WriteString("\n")
	}

	b.WriteString("## 规则\n\n")
	b.WriteString(rules(st, in.Prior, in.Constraints != "", in.HasBase))
	return b.String()
}

func kindNoun(kind string) string {
	if kind == KindParams {
		return "参数表"
	}
	return "文档"
}

// stageGuide 是这个阶段要写的章节提示。有范本时以范本为准，提示只用来查漏。
func stageGuide(st *Stage, focus []string, hasTemplate bool) string {
	var b strings.Builder
	if hasTemplate {
		b.WriteString("章节以范本为准；下面列的是这类资料通常要覆盖的内容，范本里没有、但这次需求涉及的，补在合适的位置。\n\n")
	}
	has := func(f string) bool {
		for _, x := range focus {
			if x == f {
				return true
			}
		}
		return false
	}
	switch stageRole(st) {
	case "outline":
		b.WriteString("- 背景与目标\n- 范围（包含什么、不包含什么）\n")
		b.WriteString("- 现状：用只读工具查到的相关主机、版本、现有配置和监控情况；查不到的写“待确认”\n")
		b.WriteString("- 总体方案：架构和部署形态（主机 / 虚拟机 / Kubernetes / 云托管），画出组件关系（可以用文字或表格）\n")
		if has(FocusNetwork) {
			b.WriteString("- 网络规划：VPC / 网段划分原则（公有、私有、数据子网）、路由和出网（NAT）、安全组和防火墙的原则、负载均衡、DNS\n")
		}
		if has(FocusKubernetes) {
			b.WriteString("- Kubernetes 方案：集群形态、命名空间划分、入口（Ingress / Gateway）、存储、权限\n")
		}
		if has(FocusTerraform) {
			b.WriteString("- 基础设施即代码：哪些资源由 Terraform 管、state 放在哪里并加锁、模块怎么划分、环境之间怎么区分\n")
		}
		if has(FocusAnsible) {
			b.WriteString("- 配置管理：哪些主机配置由 Ansible 管、inventory 怎么分组、role 怎么划分\n")
		}
		if has(FocusCloud) {
			b.WriteString("- 云资源：账号和区域、计算和存储规格的选型原则、托管服务、IAM 最小权限\n")
		}
		if has(FocusMonitoring) {
			b.WriteString("- 监控和告警：要看的指标、告警原则、看板\n")
		}
		b.WriteString("- 安全和权限：最小权限；密码、密钥只写凭据引用名\n- 风险和回退方案\n- 实施步骤和里程碑\n- 待确认事项（列表）\n")
	case "detail":
		b.WriteString("- 变更对象清单：逐项列出涉及的主机、节点、云资源、命名空间等\n")
		if has(FocusNetwork) {
			b.WriteString("- 网络详细：子网划分表（名称、CIDR、可用区、用途）、路由表、安全组 / 防火墙规则表（方向、协议、端口、来源或目标、用途）、负载均衡的监听和健康检查、DNS 记录\n")
		}
		if has(FocusKubernetes) {
			b.WriteString("- Kubernetes 详细：命名空间、工作负载（副本数、资源请求和上限、探针）、Service / Ingress / Gateway、存储类和 PVC、RBAC、NetworkPolicy\n")
		}
		if has(FocusTerraform) {
			b.WriteString("- Terraform 详细：provider 和版本约束、backend（state 位置、锁）、模块和目录结构、变量清单、输出\n")
		}
		if has(FocusAnsible) {
			b.WriteString("- Ansible 详细：inventory 分组和主机变量、role 清单和执行顺序、幂等性、标签、先用 --check 预演\n")
		}
		if has(FocusCloud) {
			b.WriteString("- 云资源详细：实例规格、磁盘、托管服务配置、IAM 角色和策略\n")
		}
		if has(FocusMonitoring) {
			b.WriteString("- 监控详细：采集的指标、告警规则（表达式、阈值、持续时间、级别）、看板\n")
		}
		b.WriteString("- 实施步骤：逐步写，每一步写清楚怎么确认做对了\n- 回退步骤\n- 验证方法\n- 待确认事项（列表）\n")
	case "params":
		b.WriteString("把前面阶段定下的、和环境里查到的具体值整理成一张参数表，后面写自动化代码直接用它。\n\n")
		b.WriteString("表头固定为：\n\n| 分类 | 参数 | 值 | 出处 | 说明 |\n| --- | --- | --- | --- | --- |\n\n")
		fmt.Fprintf(&b, "分类建议用：%s。\n", strings.Join(paramCategories(focus), "、"))
		b.WriteString("每个参数一行，参数名写具体（例如“私有子网 A 的 CIDR”而不是“CIDR”）；网段、端口、版本号、规格、副本数、路径、账号名、凭据引用名都要列出来。\n")
	default:
		b.WriteString("按范本的章节写；没有范本时，写清楚目的、前提条件、步骤（每一步怎么确认）、回退方法和待确认事项。\n")
	}
	return b.String()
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

// rules 是每次都要带的规则。hasBase 表示阶段合并到已有文档：参数表的出处多认一种“现状”。
func rules(st *Stage, prior []priorStage, constrained, hasBase bool) string {
	var b strings.Builder
	n := 1
	line := func(format string, args ...any) {
		fmt.Fprintf(&b, "%d. "+format+"\n", append([]any{n}, args...)...)
		n++
	}
	if st.Kind == KindParams {
		line("只输出参数表：可以先写一行一级标题，然后是表格；不要写开场白和结束语。")
		var stages []string
		for _, p := range prior {
			stages = append(stages, fmt.Sprintf("阶段%d", p.Seq))
		}
		stageText := "（现在还没有已定稿的阶段）"
		if len(stages) > 0 {
			stageText = "：" + strings.Join(stages, "、")
		}
		if hasBase {
			line("“出处”一列只能写五种：查到的写来源编号如 [E3]；需求里写明的写“需求”；前面定稿阶段里定下的写“阶段N”%s；现状里原来就有、这次没改的写“现状”；都不是的写“待确认”，并且**值留空**。", stageText)
		} else {
			line("“出处”一列只能写四种：查到的写来源编号如 [E3]；需求里写明的写“需求”；前面定稿阶段里定下的写“阶段N”%s；都不是的写“待确认”，并且**值留空**。", stageText)
		}
		line("不许编值，也不许照抄范本里的值。程序会逐行检查：没有出处、出处不对、引用了不存在的来源编号的值，都会被清空改成待确认。")
	} else {
		line("只输出这份文档的 Markdown 正文，从一级标题开始；不要写开场白和结束语。")
		line("环境里的实际情况（主机名、IP、版本、现有配置、资源用量）先用只读工具查，查到的写进去并标来源编号如 [E1]；查不到的写“待确认”，不要编。")
		line("范本只当格式和写法参考，里面的 IP、主机名、账号、阈值、名称不能照抄。")
	}
	if constrained {
		if st.Kind == KindParams {
			line("参数必须符合组织约束；约束要求必须有的参数都要列出来（没有依据就写“待确认”）。做不到约束的地方在“说明”里写明原因。程序会按约束检查网段、端口和必填参数。")
		} else {
			line("内容必须符合组织约束；做不到的地方单独写一节“和组织约束的冲突”，说明原因和建议。")
		}
	}
	line("密码、密钥、令牌一律只写凭据的引用名（例如 credentials/db_password），不写明文。")
	line("你只有只读工具，不要尝试执行任何修改操作；需要执行的步骤写进文档，由人去做。")
	return b.String()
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
