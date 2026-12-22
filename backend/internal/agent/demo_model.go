package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
)

// DemoModel 是内置的“演示模型”：不连接任何大模型服务，按关键词决定调用哪个工具，
// 再把工具结果原样整理成答复。
//
// 它有两个用途：
//  1. 还没有配置 API Key 时，也能把“提问 → 调工具 → 带来源答复”的整条链路跑通，方便联调；
//  2. 自动化测试需要结果可预测，真实大模型每次回答都不一样，不适合做测试。
//
// 它的答复开头会明确标注“演示模型”，不会被误认为真实分析。
//
// 个人记忆（chat/usermemory.go）也能用它走一遍：问题里有“记住”时调用记一笔（requested_by_user），
// 带着记忆索引时答复末尾引用前几条 [M编号]，界面上的“记住了”“用到 N 条记忆”提示就能联调；
// 当记忆整理员时交一份空的整理结果（不改记忆），“立即整理”能走完。
//
// 多 Agent（team.go）也能用它走一遍，不花 token：问题里有“分头查”时，主管列计划、派两个子 Agent（查服务器清单、查 CPU），
// 等它们交报告再汇总；问题里同时有“问我”时再发一张询问卡片。子 Agent 按派活内容里的关键词照常查；
// 当复核员时说没发现问题。
type DemoModel struct {
	tools map[string]bool // 这一轮能用的工具（WithTools 给的）；nil 表示没说，按都能用
}

// 编译期检查：DemoModel 满足 Eino 的 ToolCallingChatModel 接口。
var _ model.ToolCallingChatModel = (*DemoModel)(nil)

// NewDemoModel 创建演示模型。
func NewDemoModel() *DemoModel { return &DemoModel{} }

// WithTools 是接口要求的方法。演示模型知道所有工具的名字，不需要工具描述，只记下这一轮有哪些工具。
func (m *DemoModel) WithTools(infos []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	names := make(map[string]bool, len(infos))
	for _, info := range infos {
		names[info.Name] = true
	}
	return &DemoModel{tools: names}, nil
}

// has 这一轮能不能用某个工具。
func (m *DemoModel) has(name string) bool { return m.tools == nil || m.tools[name] }

// withCallTools 调用时用选项给了工具（Eino 的 Agent 每次调用模型时用 model.WithTools 选项传工具）时，以选项为准。
func (m *DemoModel) withCallTools(opts []model.Option) *DemoModel {
	options := model.GetCommonOptions(&model.Options{}, opts...)
	if len(options.Tools) == 0 {
		return m
	}
	names := make(map[string]bool, len(options.Tools))
	for _, info := range options.Tools {
		names[info.Name] = true
	}
	return &DemoModel{tools: names}
}

// Generate 根据对话内容决定下一步：调用工具，或者写最终答复。
func (m *DemoModel) Generate(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	m = m.withCallTools(opts)
	question, toolResults := currentTurn(input)
	step := len(toolResults)

	// 每晚整理记忆的整理员（usermemory，prompts/memory/consolidate-system.md）：演示模型不改任何记忆，只交一份空的整理结果。
	if len(input) > 0 && input[0].Role == schema.System && strings.HasPrefix(input[0].Content, "你是 SimpleOps 的记忆整理员") {
		return schema.AssistantMessage(`{"operations": []}`, nil), nil
	}

	// 复核员（review.go）：演示模型不挑毛病，结论要点一律通过
	if len(input) > 0 && input[0].Role == schema.System && strings.HasPrefix(input[0].Content, "你是 SimpleOps 的复核员") {
		return schema.AssistantMessage(`{"ok": true, "issues": []}`, nil), nil
	}
	// 多 Agent 演示：主管派两个子 Agent，等报告，汇总
	if msg := m.teamStep(input); msg != nil {
		return msg, nil
	}

	// 对话服务要求这一步必须调用某个工具时（tool_choice 指定函数，见 forced.go），照做。
	if call := forcedCall(question, step, opts); call != nil {
		return schema.AssistantMessage("", []schema.ToolCall{*call}), nil
	}

	// 第 1 步：根据问题里的关键词选择第一个工具。
	if step == 0 {
		// 演示“没检索就说知识库里没有”（真实模型多轮对话后常犯的错），用来测对话服务的兜底（chat/knowledge.go）。
		if strings.Contains(question, "知识库有没有") {
			return schema.AssistantMessage(demoPrefix+"知识库里没有相关文档，下面是通用经验：发布前先在测试环境验证。", nil), nil
		}
		if call := m.noteCall(question); call != nil {
			return schema.AssistantMessage("", []schema.ToolCall{*call}), nil
		}
		if call := firstToolCall(question); call != nil {
			return schema.AssistantMessage("", []schema.ToolCall{*call}), nil
		}
		return schema.AssistantMessage(demoPrefix+
			"这个问题不需要查询现场数据，我是演示模型，无法给出真正的分析。"+
			"可以试试问：**最近一小时 CPU 使用率怎么样**、**磁盘还剩多少**、**有哪些服务器**、**磁盘满了怎么处理**。"+
			memoryCites(input), nil), nil
	}

	// 第 2 步：如果刚查完资源清单，而问题需要在主机上执行命令，就挑第一台主机执行。
	last := toolResults[len(toolResults)-1]
	if step == 1 && last.ToolName == tools.NameListResources {
		if command := commandFor(question); command != "" {
			if hostID := firstHostID(last.Content); hostID != "" {
				args, _ := json.Marshal(map[string]string{"host_id": hostID, "command": command, "title": "演示：" + command})
				return schema.AssistantMessage("", []schema.ToolCall{toolCall(2, tools.NameRunCommand, string(args))}), nil
			}
		}
	}

	// 最后一步：把每个工具结果的摘要和证据编号整理成答复。
	return schema.AssistantMessage(summarizeResults(toolResults)+reviewSnippets(input)+memoryCites(input), nil), nil
}

// demoUpdates 是主管对话里接进来的“新进展”的开头（desk.go 的 updatesNote）：不是用户的问题。
const demoUpdates = "【新进展】"

// demoNudge 是程序提醒的开头（review.go 的 reviewNudgeNote）：也不是用户的问题。
const demoNudge = "【程序提醒】"

// demoEvidenceID 匹配报告和新进展里的证据编号。
var demoEvidenceID = regexp.MustCompile(`\[E\d+\]`)

// teamStep 是多 Agent 演示的主管：问题里有“分头查”、这一轮能派子 Agent 时，
// 先列计划并派两个子 Agent（问题里有“问我”时再发一张询问卡片），再等报告；开着复核时写答复前先交复核员
// （子 Agent 还没交完报告、复核员不收时，再等一次报告再交），最后把报告汇总成答复。不是这种情况返回 nil。
func (m *DemoModel) teamStep(input []*schema.Message) *schema.Message {
	if m.tools == nil || !m.tools[NameDispatchAgent] {
		return nil
	}
	question, start := "", -1
	for i, msg := range input {
		// 接进来的新进展、程序提醒（review.go 的 reviewNudgeNote）也是用户消息，但不是用户的问题
		if msg.Role == schema.User && !strings.HasPrefix(msg.Content, demoUpdates) && !strings.HasPrefix(msg.Content, demoNudge) {
			question, start = msg.Content, i
		}
	}
	question, _, _ = strings.Cut(question, "\n\n---\n")
	if start < 0 || !strings.Contains(question, "分头查") {
		return nil
	}
	called := map[string]bool{}
	var later strings.Builder // 派出以后收到的：wait_agents 的结果、接进来的新进展
	// refused：交复核时被退回（子 Agent 还在查，或者有没看过的新进展）；running：退回的原因是子 Agent 还在查
	lastTool, refused, running, passed := "", false, false, false
	for _, msg := range input[start+1:] {
		for _, call := range msg.ToolCalls {
			called[call.Function.Name] = true
		}
		if msg.Role == schema.Tool && (msg.ToolName == NameWaitAgents || msg.ToolName == NameReviewFindings) || msg.Role == schema.User {
			later.WriteString(msg.Content + "\n")
		}
		if msg.Role == schema.Tool {
			lastTool = msg.ToolName
			if msg.ToolName == NameReviewFindings {
				refused = strings.Contains(msg.Content, "这次不算复核")
				running = refused && strings.Contains(msg.Content, "子 Agent 在查")
				passed = passed || !refused
			}
		}
	}
	ids := demoEvidenceID.FindAllString(later.String(), -1)
	seen := map[string]bool{}
	cite := ""
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			cite += id
		}
	}
	review := func(n int) *schema.Message {
		args, _ := json.Marshal(map[string]any{"points": []string{"演示：服务器清单查过了 " + cite, "演示：最近一小时的 CPU 查过了 " + cite}})
		return schema.AssistantMessage("", []schema.ToolCall{toolCall(n, NameReviewFindings, string(args))})
	}
	switch {
	case !called[NameDispatchAgent]:
		var calls []schema.ToolCall
		if m.has(NameUpdatePlan) {
			calls = append(calls, toolCall(1, NameUpdatePlan,
				`{"items":[{"text":"演示：登记了哪些服务器","status":"在查"},{"text":"演示：最近一小时 CPU 高不高","status":"在查"}]}`))
		}
		calls = append(calls,
			toolCall(2, NameDispatchAgent, `{"title":"查服务器清单","goal":"列出登记的服务器和中间件","deliverable":"几台、分别是什么"}`),
			toolCall(3, NameDispatchAgent, `{"title":"查 CPU","goal":"看最近一小时的 CPU 使用率","deliverable":"最高的是哪台、多少"}`))
		if strings.Contains(question, "问我") && m.has(NameAskUser) {
			calls = append(calls, toolCall(4, NameAskUser,
				`{"question":"演示：先细查哪一边？","options":["应用服务器","数据库"],"recommended":0,"pauses":"演示：按你选的那边细查"}`))
		}
		return schema.AssistantMessage("", calls)
	case !called[NameWaitAgents]:
		return schema.AssistantMessage("", []schema.ToolCall{toolCall(5, NameWaitAgents, `{"seconds":120}`)})
	case !m.has(NameReviewFindings) || passed:
	case !called[NameReviewFindings]:
		return review(6)
	case running && lastTool == NameReviewFindings:
		return schema.AssistantMessage("", []schema.ToolCall{toolCall(7, NameWaitAgents, `{"seconds":120}`)})
	case refused:
		return review(8)
	}
	return schema.AssistantMessage(demoPrefix+"两个子 Agent 都交了报告（右侧“协作”页签能看到每个的经过）。"+
		"服务器清单和最近一小时的 CPU 都查过了 "+cite+"。", nil)
}

// noteCall 问题里有“记住”时调用记一笔，把“记住”后面的话记下（演示主动记忆）。
func (m *DemoModel) noteCall(question string) *schema.ToolCall {
	_, rest, ok := strings.Cut(question, "记住")
	rest = strings.TrimLeft(strings.TrimSpace(rest), "：:，, ")
	if !ok || rest == "" || !m.has(tools.NameNoteMemory) {
		return nil
	}
	args, _ := json.Marshal(map[string]any{"content": rest, "requested_by_user": true})
	call := toolCall(1, tools.NameNoteMemory, string(args))
	return &call
}

// demoMemoryLine 匹配系统提示词里记忆索引的一条（prompts/chat/user-memory.tmpl：“- M12（偏好）：……”）。
var demoMemoryLine = regexp.MustCompile(`(?m)^- M(\d+)（`)

// memoryCites 带着个人记忆索引时，在答复末尾引用前两条（演示“用到 N 条记忆”）。
func memoryCites(input []*schema.Message) string {
	if len(input) == 0 || input[0].Role != schema.System {
		return ""
	}
	found := demoMemoryLine.FindAllStringSubmatch(input[0].Content, 2)
	if len(found) == 0 {
		return ""
	}
	cite := ""
	for _, m := range found {
		cite += "[M" + m[1] + "]"
	}
	return "\n\n演示：按你的个人记忆来 " + cite
}

// Stream 把 Generate 的结果切成小段逐段返回，模拟真实模型的逐字输出。
func (m *DemoModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	if len(msg.ToolCalls) > 0 {
		return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
	}
	runes := []rune(msg.Content)
	var chunks []*schema.Message
	for i := 0; i < len(runes); i += 6 {
		end := min(i+6, len(runes))
		chunks = append(chunks, schema.AssistantMessage(string(runes[i:end]), nil))
	}
	return schema.StreamReaderFromArray(chunks), nil
}

const demoPrefix = "> 这是**演示模型**的输出，仅用于联调，不代表真实大模型的分析。\n\n"

// currentTurn 找出本轮的用户问题，以及问题之后的所有工具结果。
func currentTurn(input []*schema.Message) (string, []*schema.Message) {
	lastUser := -1
	for i, msg := range input {
		if msg.Role == schema.User {
			lastUser = i
		}
	}
	if lastUser < 0 {
		return "", nil
	}
	var results []*schema.Message
	for _, msg := range input[lastUser+1:] {
		if msg.Role == schema.Tool {
			results = append(results, msg)
		}
	}
	// 问题后面可能接着本轮附件、自动检索到的知识库段落（以“---”分开），演示模型只看用户自己写的问题。
	question, _, _ := strings.Cut(input[lastUser].Content, "\n\n---\n")
	// 子 Agent 收到的派活（team.go 的 renderBrief；重启的写在引用里）后面列着工具名（里面有 memory 这样的词），只看活和目标
	if _, job, ok := strings.Cut(question, "你的活："); ok {
		question, _, _ = strings.Cut(job, "交什么：")
	}
	return question, results
}

// forcedCall 是调用选项里指定必须调用的工具（只认指定一个工具的写法），没有指定时返回 nil。
func forcedCall(question string, step int, opts []model.Option) *schema.ToolCall {
	options := model.GetCommonOptions(&model.Options{}, opts...)
	if options.ToolChoice == nil || *options.ToolChoice != schema.ToolChoiceForced || len(options.AllowedToolNames) != 1 {
		return nil
	}
	var args []byte
	switch name := options.AllowedToolNames[0]; name {
	case tools.NameSearchKnowledge:
		args, _ = json.Marshal(map[string]string{"query": question})
	case tools.NameReadSimpleOpsDocs:
		args, _ = json.Marshal(map[string]string{"page": "index"})
	default:
		args = []byte(`{}`)
	}
	call := toolCall(step+1, options.AllowedToolNames[0], string(args))
	return &call
}

// firstToolCall 按关键词选择第一个工具，没有匹配时返回 nil（直接回答）。
func firstToolCall(question string) *schema.ToolCall {
	q := strings.ToLower(question)
	switch {
	case containsAny(q, "cpu", "负载", "load"):
		args := `{"promql":"100 - avg by (instance) (rate(node_cpu_seconds_total{mode=\"idle\"}[5m])) * 100","start":"now-1h","title":"演示：最近一小时 CPU 使用率(%)"}`
		call := toolCall(1, tools.NameQueryPrometheus, args)
		return &call
	case containsAny(q, "内存", "memory"):
		args := `{"promql":"(1 - node_memory_MemAvailable_bytes / node_memory_MemTotal_bytes) * 100","start":"now-1h","title":"演示：最近一小时内存使用率(%)"}`
		call := toolCall(1, tools.NameQueryPrometheus, args)
		return &call
	case containsAny(q, "怎么处理", "手册", "文档", "怎么办", "步骤"):
		args, _ := json.Marshal(map[string]string{"query": question})
		call := toolCall(1, tools.NameSearchKnowledge, string(args))
		return &call
	case commandFor(q) != "" || containsAny(q, "服务器", "主机", "资源", "机器"):
		call := toolCall(1, tools.NameListResources, `{}`)
		return &call
	default:
		return nil
	}
}

// commandFor 按关键词选择要执行的只读命令。
func commandFor(question string) string {
	q := strings.ToLower(question)
	switch {
	case containsAny(q, "磁盘", "disk", "空间"):
		return "df -h"
	case containsAny(q, "进程", "process"):
		return "ps aux --sort=-%cpu | head -n 10"
	case containsAny(q, "日志", "报错", "error"):
		return `journalctl -p err --since "1 hour ago" --no-pager | tail -n 30`
	case containsAny(q, "服务", "service"):
		return "systemctl list-units --type=service --state=failed --no-pager"
	default:
		return ""
	}
}

// firstHostID 从 list_resources 的结果里取出第一台主机的 ID。
func firstHostID(toolResult string) string {
	var out struct {
		Data struct {
			Hosts []struct {
				ID string `json:"id"`
			} `json:"hosts"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(toolResult), &out) != nil || len(out.Data.Hosts) == 0 {
		return ""
	}
	return out.Data.Hosts[0].ID
}

// summarizeResults 把工具结果整理成演示答复，每条都带证据编号。
func summarizeResults(results []*schema.Message) string {
	var b strings.Builder
	b.WriteString(demoPrefix)
	b.WriteString("本轮查询结果如下：\n\n")
	for _, result := range results {
		var out tools.Output
		if err := json.Unmarshal([]byte(result.Content), &out); err != nil {
			fmt.Fprintf(&b, "- %s：结果无法解析\n", tools.BuiltinLabel(result.ToolName))
			continue
		}
		cite := ""
		for _, id := range out.EvidenceIDs {
			cite += "[" + id + "]"
		}
		fmt.Fprintf(&b, "- **%s**（状态 %s）：%s %s\n", tools.BuiltinLabel(result.ToolName), out.Status, out.Summary, cite)
	}
	return b.String()
}

// reviewSnippets 把本轮执行过的 PromQL 和命令列成代码块，方便用户复制后自己复核。
// 真实大模型也会在答复里给出命令；演示模型用它让界面上的“复制”按钮有内容可测。
func reviewSnippets(input []*schema.Message) string {
	lastUser := -1
	for i, msg := range input {
		if msg.Role == schema.User {
			lastUser = i
		}
	}
	var b strings.Builder
	for _, msg := range input[lastUser+1:] {
		for _, call := range msg.ToolCalls {
			var args struct {
				PromQL  string `json:"promql"`
				Command string `json:"command"`
			}
			if json.Unmarshal([]byte(call.Function.Arguments), &args) != nil {
				continue
			}
			switch {
			case args.PromQL != "":
				fmt.Fprintf(&b, "```promql\n%s\n```\n", args.PromQL)
			case args.Command != "":
				fmt.Fprintf(&b, "```bash\n%s\n```\n", args.Command)
			}
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "\n可以复制下面的查询或命令自己复核：\n\n" + b.String()
}

// toolCall 构造一个工具调用。
func toolCall(n int, name, arguments string) schema.ToolCall {
	return schema.ToolCall{
		ID:       fmt.Sprintf("demo_call_%d", n),
		Type:     "function",
		Function: schema.FunctionCall{Name: name, Arguments: arguments},
	}
}

// containsAny 判断文本是否包含任意一个关键词。
func containsAny(text string, keywords ...string) bool {
	for _, k := range keywords {
		if strings.Contains(text, k) {
			return true
		}
	}
	return false
}
