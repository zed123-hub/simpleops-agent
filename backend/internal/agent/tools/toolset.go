// Package tools 定义大模型可以调用的“工具”。
//
// 工具是大模型接触真实世界的唯一途径，每个工具只做一件明确的、只读的事：
//
//	list_resources        查看资源登记（有哪些主机、中间件）
//	query_prometheus      查询 Prometheus 指标
//	query_logs            查询日志（Loki 等，见 logsource 包），只在环境里登记了日志来源时提供（见 query_logs.go）
//	run_readonly_command  在登记的主机上执行只读命令
//	search_knowledge      检索知识库
//	load_skill            加载运维人员写好的技能（排查步骤），只在有可加载的技能时提供（见 load_skill.go）
//	read_attachment       按行读取用户在本会话上传的附件，只在会话里有附件时提供（见 read_attachment.go）
//	read_simpleops_docs   查 SimpleOps 自己的官方文档（产品说明，不是本环境的资料），只在配置了来源时提供
//	lookup_vendor_docs    按版本查软件的官方发布资料（发布说明、漏洞），只在“设定 › 联网资料”打开时提供（见 vendordocs 包）
//	mcp_<接入ID>__<工具名>  项目方 MCP 服务里允许调用的工具（见 mcp_tools.go）
//
// 设定页面上可以停用内置工具、整个 MCP 接入或其中的某个工具（见 capability 包）。
// 停用的工具不会交给模型，模型连它的名字都看不到；开关只能收紧，不能突破只读规则和 allowed_tools。
//
// 内置工具只覆盖通用的接入方式（SSH、Prometheus 查询接口、日志系统的查询接口）。
// 项目特有的中间件（Grafana、CloudWatch……）由项目方提供 MCP 服务接入，Agent 不内置。
//
// 每个工具都遵守同样的约定：
//  1. 只能访问本轮对话所在“项目 + 环境”里登记过的资源；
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
	"github.com/zed123-hub/simpleops-agent/internal/productdocs"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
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
	NameReadAttachment:  "读取附件",
	// 官方文档和知识库分开显示，免得看成在查生产资料
	NameReadSimpleOpsDocs: "查 SimpleOps 官方文档",
	// 外部官方资料单独显示：说明的是软件本身，不是本环境
	NameLookupVendorDocs: "查外部官方资料",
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
	Knowledge rag.Searcher       // 知识库检索（为 nil 时 search_knowledge 返回“知识库未启用”）
	MCP       *mcpclient.Manager // 为 nil 时不加载任何 MCP 工具
	// ProductDocs 是 SimpleOps 官方文档（联网按版本取，断网读安装包副本）。为 nil 时不提供 read_simpleops_docs。
	ProductDocs *productdocs.Docs
	// VendorDocs 是联网查官方资料。为 nil 或设定里没打开时不提供 lookup_vendor_docs。
	VendorDocs        *vendordocs.Service
	PrometheusTimeout time.Duration
	LogTimeout        time.Duration // 查日志的超时，为 0 时用 30 秒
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
	// Attachments 是会话里的附件，为空时不提供 read_attachment 工具。附件是用户自己给的材料，不受工具开关影响。
	Attachments []AttachmentDoc
	// Unattended 为 true 表示没有人看着（任务、故障自动调查）：联网查官方资料要在设定里单独允许。
	Unattended bool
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
	labels     map[string]string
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
	scope    inventory.Scope
	location *time.Location // 环境时区，用来解析“昨天下午三点”这类时间
	recorder *evidence.Recorder
	switches Switches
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
	rc := &runContext{deps: deps, scope: turn.Scope, location: location, recorder: turn.Recorder, switches: switches}

	builders := []builtinBuilder{
		{NameListResources, newListResourcesTool},
		{NameQueryPrometheus, newQueryPrometheusTool},
		{NameRunCommand, newRunCommandTool},
		{NameSearchKnowledge, newSearchKnowledgeTool},
	}
	// 环境里没登记日志来源时不提供 query_logs（省下工具说明的 token），也不算“停用”
	if len(deps.Inventory.LogSources(turn.Scope)) > 0 {
		builders = append(builders, builtinBuilder{NameQueryLogs, newQueryLogsTool})
	}
	// 官方文档没有可用来源（没填地址、也没有安装包副本）时不提供，也不算“停用”
	if deps.ProductDocs != nil && deps.ProductDocs.Available() {
		builders = append(builders, builtinBuilder{NameReadSimpleOpsDocs, newReadSimpleOpsDocsTool})
	}
	// 联网查官方资料：设定里没打开（无人值守时还要单独允许）就不提供，也不算“停用”
	if deps.VendorDocs.Available(turn.Unattended) && len(deps.VendorDocs.Enabled()) > 0 {
		builders = append(builders, builtinBuilder{NameLookupVendorDocs, newLookupVendorDocsTool})
	}
	ts := &Toolset{labels: map[string]string{}}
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
		}
	}
	if len(turn.Skills) > 0 {
		ts.Tools = append(ts.Tools, newLoadSkillTool(rc, turn.Skills))
	}
	if len(turn.Attachments) > 0 {
		ts.Tools = append(ts.Tools, newReadAttachmentTool(rc, turn.Attachments))
	}

	mcpTools, mcpLabels, unavailable, disabled := buildMCPTools(ctx, rc)
	ts.Tools = append(ts.Tools, mcpTools...)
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
	saved := rc.recorder.Add(item)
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
