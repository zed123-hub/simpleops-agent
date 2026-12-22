// Package tools 定义大模型可以调用的“工具”。
//
// 工具是大模型接触真实世界的唯一途径，每个工具只做一件明确的、只读的事：
//
//	list_resources        查看资源登记（有哪些主机、中间件）
//	query_prometheus      查询 Prometheus 指标
//	query_logs            查询日志（Loki 等，见 logsource 包），只在环境里登记了日志来源时提供（见 query_logs.go）
//	run_readonly_command  在登记的主机上执行只读命令
//	compare_environments  在几个环境的对应主机上执行同一条只读命令并比较输出（有别的环境可查时提供，见 compare_environments.go）
//	search_knowledge      检索知识库
//	load_skill            加载运维人员写好的技能（排查步骤），只在有可加载的技能时提供（见 load_skill.go）
//	read_attachment       按行读取用户在本会话上传的附件，只在会话里有附件时提供（见 read_attachment.go）
//	read_simpleops_docs   查 SimpleOps 自己的官方文档（产品说明，不是本环境的资料），只在配置了来源时提供
//	lookup_vendor_docs    按版本查软件的官方发布资料（发布说明、漏洞），只在“设定 › 联网资料”打开时提供（见 vendordocs 包）
//	note_memory           记一笔：记下这位用户的偏好、习惯、他说过的情况（个人记忆，只在个人会话里提供，见 memory_tools.go）
//	search_memory         查这位用户自己的记忆（同上）
//	mcp_<接入ID>__<工具名>  项目方 MCP 服务里允许调用的工具（见 mcp_tools.go）
//
// 设定页面上可以停用内置工具、整个 MCP 接入或其中的某个工具（见 capability 包）。
// 停用的工具不会交给模型，模型连它的名字都看不到；开关只能收紧，不能突破只读规则和 allowed_tools。
//
// 内置工具只覆盖通用的接入方式（SSH、Prometheus 查询接口、日志系统的查询接口）。
// 项目特有的中间件（Grafana、CloudWatch……）由项目方提供 MCP 服务接入，Agent 不内置。
//
// 每个工具都遵守同样的约定：
//  1. 只能访问本轮对话所在“项目 + 环境”里登记过的资源；内置只读工具可以按 environment 参数
//     查同一项目别的环境（用那个环境的资源和凭据，规矩见 crossenv.go）；
//  2. 每执行一次就在 evidence.Recorder 里留下一条证据（成功、无数据、失败、被拒绝都记）；
//  3. 把证据编号放进返回结果，让模型在答复里用 [E1] 注明出处；
//  4. 查询失败不返回 Go 错误，而是把失败原因作为结果交给模型，
//     让模型如实告诉用户“查不到/查询失败”，而不是整轮对话直接中断。
package tools

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/cloudwego/eino/components/tool"

	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient"
	"github.com/zed123-hub/simpleops-agent/internal/connector/sshexec"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/knowledge"
	"github.com/zed123-hub/simpleops-agent/internal/productdocs"
	"github.com/zed123-hub/simpleops-agent/internal/vendordocs"
)

// 工具名称。模型按这些名字调用工具。
const (
	NameListResources   = "list_resources"
	NameQueryPrometheus = "query_prometheus"
	NameRunCommand      = "run_readonly_command"
	NameSearchKnowledge = "search_knowledge"
	NameLoadSkill       = "load_skill"
)

// builtinLabels 是内置工具的中文显示名，页面上展示“正在查询 Prometheus”之类的进度。
var builtinLabels = map[string]string{
	NameListResources:   "查看资源登记",
	NameQueryPrometheus: "查询 Prometheus",
	NameQueryLogs:       "查询日志",
	NameRunCommand:      "执行只读命令",
	NameSearchKnowledge: "检索知识库",
	NameLoadSkill:       "加载技能",
	NameLoadTools:       "加载工具说明",
	NameReadAttachment:  "读取附件",
	// 官方文档和知识库分开显示，免得看成在查生产资料
	NameReadSimpleOpsDocs: "查 SimpleOps 官方文档",
	// 外部官方资料单独显示：说明的是软件本身，不是本环境
	NameLookupVendorDocs: "查外部官方资料",
	// 个人记忆：记的、查的都是这位用户自己的，不是系统的事实
	NameNoteMemory:   "记一笔",
	NameSearchMemory: "查记忆",
}

// BuiltinLabel 返回内置工具的中文显示名，不认识的工具直接用工具名。
func BuiltinLabel(name string) string {
	if label, ok := builtinLabels[name]; ok {
		return label
	}
	return name
}

// Deps 是工具需要的长期依赖，服务启动时创建一次，所有对话共用。
type Deps struct {
	Inventory *inventory.Inventory
	SSH       *sshexec.Executor
	Knowledge knowledge.Searcher // 知识库检索：自家知识库 + 勾成知识库的 MCP（为 nil 或当前环境一个都没接时不提供 search_knowledge）
	MCP       *mcpclient.Manager // 为 nil 时不加载任何 MCP 工具
	// ProductDocs 是 SimpleOps 官方文档（联网按版本取，断网读安装包副本）。为 nil 时不提供 read_simpleops_docs。
	ProductDocs *productdocs.Docs
	// VendorDocs 是联网查官方资料。为 nil 或设定里没打开时不提供 lookup_vendor_docs。
	VendorDocs        *vendordocs.Service
	PrometheusTimeout time.Duration
	LogTimeout        time.Duration // 查日志的超时，为 0 时用 30 秒
	// Auditor 记跨环境查询的操作日志（crossenv.go）。为 nil 时只写日志。
	Auditor *Auditor
}

// Switches 是设定页面上的工具开关（capability.Set 实现了它）。
type Switches interface {
	BuiltinDisabled(name string) bool
	ServerDisabled(serverID string) bool
	MCPToolDisabled(serverID, tool string) bool
}

// allEnabled 是“没有任何开关被关掉”，Turn.Switches 为空时用它。
type allEnabled struct{}

func (allEnabled) BuiltinDisabled(string) bool         { return false }
func (allEnabled) ServerDisabled(string) bool          { return false }
func (allEnabled) MCPToolDisabled(string, string) bool { return false }

// Turn 是一轮对话专属的信息：在哪个项目环境、证据记到哪里、哪些工具被停用、有哪些技能可以加载。
type Turn struct {
	Scope    inventory.Scope
	Recorder *evidence.Recorder
	// Switches 是设定页面上的工具开关，为空表示全部启用。
	Switches Switches
	// Skills 是本轮可以按需加载的技能（自动匹配的候选），为空时不提供 load_skill 工具。
	Skills []SkillDoc
	// Pinned 是固定加载的技能（全文已经写进提示词）：启用工具目录时，正文里提到的工具开头就带完整说明（catalog.go）。
	Pinned []SkillDoc
	// Attachments 是会话里的附件，为空时不提供 read_attachment 工具。附件是用户自己给的材料，不受工具开关影响。
	Attachments []AttachmentDoc
	// Unattended 为 true 表示没有人看着（任务、故障自动调查）：联网查官方资料要在设定里单独允许，
	// 也不能查别的环境（除非 CrossEnv）。
	Unattended bool
	// CrossEnv 为 true 表示没人看着时也允许查同一项目别的环境（打开了“允许查别的环境”的任务，环境比对用）。
	// 有人看着的会话本来就能查，不看这个。
	CrossEnv bool
	// SwitchesFor 读别的环境的工具开关（跨环境查询时那边停用的工具这边也不能用）。为空时当作全部启用。
	SwitchesFor func(ctx context.Context, scope inventory.Scope) (Switches, error)
	// Actor 和 ConversationID 记进跨环境查询的操作日志：谁问的、哪个会话。
	Actor          string
	ConversationID uint
	// Memory 是提问人的个人记忆（个人会话、有账号、环境打开了记忆时才有），为空时不提供 note_memory、search_memory。
	// 不受工具开关影响：记忆的开关是记忆页上按环境的那一个。
	Memory Memory
}

// Toolset 是一轮对话可用的全部工具。
type Toolset struct {
	Tools []tool.BaseTool
	// Unavailable 是本轮用不了的 MCP 接入及原因（连不上、在资源管理里停用），会写进提示词，让模型如实告诉用户。
	Unavailable []string
	// Disabled 是在资源管理里停用的内置工具和 MCP 工具（显示名），同样写进提示词。
	Disabled []string
	// ProductDocs 为 true 表示本轮提供了 read_simpleops_docs，提示词据此加上官方文档的规则。
	ProductDocs bool
	// Logs 为 true 表示本轮提供了 query_logs，提示词据此加上查日志的规则。
	Logs bool
	// VendorDocs 为 true 表示本轮提供了 lookup_vendor_docs，提示词据此加上外部官方资料的规则。
	VendorDocs bool
	// Memory 为 true 表示本轮提供了个人记忆的两个工具。
	Memory bool
	// Knowledge 为 true 表示本轮提供了 search_knowledge；为 false（没接知识库或停用了）时提示词换成没有知识库的规则。
	Knowledge bool
	// OtherEnvs 是本轮能跨过去查的同一项目别的环境；Isolated 是设了“不允许别的环境来查”的环境；
	// CrossEnvOff 为 true 表示没人看着、也没打开“允许查别的环境”，只查当前环境（crossenv.go）。提示词据此写“其他环境”一节。
	// Compare 为 true 表示本轮提供了 compare_environments（环境比对）。
	Compare     bool
	OtherEnvs   []inventory.ScopeSummary
	Isolated    []inventory.ScopeSummary
	CrossEnvOff bool
	// Catalog 是只列在目录里、按需加载的 MCP 工具（UseCatalog 启用后才有，catalog.go），提示词据此写“按需加载的工具”一节。
	// Preloaded 是启用目录时开头就带完整说明的 MCP 工具（预选的）和为什么选它。
	Catalog   []CatalogGroup
	Preloaded []evidence.ToolUse
	labels    map[string]string
	mcp       []*mcpTool // 本轮可用的 MCP 工具，按接入的登记顺序
	sel       *selection // 启用目录时不为 nil
	pinned    []SkillDoc // 固定加载的技能（Turn.Pinned）
}

// Label 返回工具的中文显示名，不认识的工具直接用工具名。
func (ts *Toolset) Label(name string) string {
	if label, ok := ts.labels[name]; ok {
		return label
	}
	return name
}

// runContext 是“一轮对话”专属的上下文：在哪个项目环境里、证据记到哪里。
// 每轮对话都会新建一套工具，绑定自己的 runContext，互不干扰。
type runContext struct {
	deps     Deps
	scope    inventory.Scope // 正在查的环境（跨环境查询时是别的环境，见 crossenv.go）
	location *time.Location  // 环境时区，用来解析“昨天下午三点”这类时间
	recorder *evidence.Recorder
	switches Switches
	// 下面是跨环境查询用的（crossenv.go）
	home           inventory.Scope // 会话所在的环境
	foreign        *foreignEnv     // 正在查别的环境时不为空，证据上标出来
	unattended     bool
	crossEnv       bool
	switchesFor    func(ctx context.Context, scope inventory.Scope) (Switches, error)
	auditor        *Auditor
	actor          string
	conversationID uint
	// toolset 是本轮的工具集合：load_skill 加载技能后，把正文里提到的目录里的工具一起加载（catalog.go）。
	toolset *Toolset
}

// Output 是所有工具返回给模型的统一格式（会被序列化成 JSON）。
type Output struct {
	// EvidenceIDs 是本次调用产生的证据编号，模型引用时写成 [E1]。
	EvidenceIDs []string `json:"evidence_ids"`
	// Status 取值 ok / empty / error / denied，含义见 evidence.Status。
	Status  string `json:"status"`
	Summary string `json:"summary"`
	// Data 是具体结果，不同工具结构不同。
	Data any `json:"data,omitempty"`
}

// builtinBuilder 是一个内置工具的名字和创建函数。
type builtinBuilder struct {
	name  string
	build func(*runContext) (tool.BaseTool, error)
}

// Build 为一轮对话创建全部工具：内置工具 + 本环境登记的 MCP 工具 + 加载技能的工具（有技能时）。
// 在资源管理里停用的工具不会创建。
func Build(ctx context.Context, deps Deps, turn Turn) (*Toolset, error) {
	location, err := deps.Inventory.Location(turn.Scope)
	if err != nil {
		return nil, err
	}
	switches := turn.Switches
	if switches == nil {
		switches = allEnabled{}
	}
	rc := &runContext{deps: deps, scope: turn.Scope, location: location, recorder: turn.Recorder, switches: switches,
		home: turn.Scope, unattended: turn.Unattended, crossEnv: turn.CrossEnv, switchesFor: turn.SwitchesFor,
		auditor: deps.Auditor, actor: firstNonEmpty(turn.Actor, "系统"), conversationID: turn.ConversationID}

	builders := []builtinBuilder{
		{NameListResources, newListResourcesTool},
		{NameQueryPrometheus, newQueryPrometheusTool},
		{NameRunCommand, newRunCommandTool},
	}
	// 当前环境没接知识库（没接自家知识库，也没有勾成知识库的 MCP）时不提供 search_knowledge，也不算“停用”：
	// Agent 不接知识库也能完整使用，提示词里关于知识库的规则一起换掉。
	if deps.Knowledge != nil && deps.Knowledge.Available(ctx, turn.Scope) {
		builders = append(builders, builtinBuilder{NameSearchKnowledge, newSearchKnowledgeTool})
	}
	// 环境里没登记日志来源时不提供 query_logs（省下工具说明的 token），也不算“停用”
	if anyLogSources(deps.Inventory, turn) {
		builders = append(builders, builtinBuilder{NameQueryLogs, newQueryLogsTool})
	}
	// 官方文档没有可用来源（没填地址、也没有安装包副本）时不提供，也不算“停用”
	if deps.ProductDocs != nil && deps.ProductDocs.Available() {
		builders = append(builders, builtinBuilder{NameReadSimpleOpsDocs, newReadSimpleOpsDocsTool})
	}
	// 环境比对：有能跨过去查的环境、当前环境没停用只读命令时提供（跟着只读命令的开关走，见 compare_environments.go）
	if len(reachableEnvironments(deps.Inventory, turn)) > 0 && !switches.BuiltinDisabled(NameRunCommand) {
		builders = append(builders, builtinBuilder{NameCompareEnvironments, newCompareEnvironmentsTool})
	}
	// 联网查官方资料：设定里没打开（无人值守时还要单独允许）就不提供，也不算“停用”
	if deps.VendorDocs.Available(turn.Unattended) && len(deps.VendorDocs.Enabled()) > 0 {
		builders = append(builders, builtinBuilder{NameLookupVendorDocs, newLookupVendorDocsTool})
	}
	ts := &Toolset{labels: map[string]string{}, OtherEnvs: reachableEnvironments(deps.Inventory, turn)}
	rc.toolset = ts
	ts.pinned = turn.Pinned
	ts.CrossEnvOff = turn.Unattended && !turn.CrossEnv
	for _, s := range deps.Inventory.Scopes() {
		if s.ProjectID == turn.Scope.ProjectID && s.Environment != turn.Scope.Environment && s.Isolated {
			ts.Isolated = append(ts.Isolated, s)
		}
	}
	for name, label := range builtinLabels {
		ts.labels[name] = label
	}
	for _, b := range builders {
		if switches.BuiltinDisabled(b.name) {
			ts.Disabled = append(ts.Disabled, fmt.Sprintf("%s（%s）", BuiltinLabel(b.name), b.name))
			continue
		}
		t, err := b.build(rc)
		if err != nil {
			return nil, fmt.Errorf("创建工具失败: %w", err)
		}
		ts.Tools = append(ts.Tools, t)
		switch b.name {
		case NameReadSimpleOpsDocs:
			ts.ProductDocs = true
		case NameQueryLogs:
			ts.Logs = true
		case NameLookupVendorDocs:
			ts.VendorDocs = true
		case NameSearchKnowledge:
			ts.Knowledge = true
		case NameCompareEnvironments:
			ts.Compare = true
		}
	}
	if len(turn.Skills) > 0 {
		ts.Tools = append(ts.Tools, newLoadSkillTool(rc, turn.Skills))
	}
	if len(turn.Attachments) > 0 {
		ts.Tools = append(ts.Tools, newReadAttachmentTool(rc, turn.Attachments))
	}
	if turn.Memory != nil {
		note, err := newNoteMemoryTool(turn.Memory)
		if err != nil {
			return nil, fmt.Errorf("创建工具失败: %w", err)
		}
		search, err := newSearchMemoryTool(turn.Memory)
		if err != nil {
			return nil, fmt.Errorf("创建工具失败: %w", err)
		}
		ts.Tools = append(ts.Tools, note, search)
		ts.Memory = true
	}

	mcpTools, mcpLabels, unavailable, disabled := buildMCPTools(ctx, rc)
	for _, t := range mcpTools {
		ts.Tools = append(ts.Tools, t)
	}
	ts.mcp = mcpTools
	for name, label := range mcpLabels {
		ts.labels[name] = label
	}
	ts.Unavailable = unavailable
	ts.Disabled = append(ts.Disabled, disabled...)
	for _, reason := range unavailable {
		log.Printf("MCP 接入不可用（%s）：%s", turn.Scope, reason)
	}
	return ts, nil
}

// record 登记一条证据，并返回包含编号的 Output。工具都通过它来留证据。
func (rc *runContext) record(item evidence.Evidence, data any) Output {
	saved := rc.add(item)
	return Output{
		EvidenceIDs: []string{saved.ID},
		Status:      string(saved.Status),
		Summary:     saved.Summary,
		Data:        data,
	}
}

// truncate 把过长的文字截断到 maxRunes 个字符，并注明已截断。
func truncate(text string, maxRunes int) string {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes]) + "\n…（内容过长，已截断）"
}
