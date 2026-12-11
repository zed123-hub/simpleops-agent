package agent

import (
	"context"
	"encoding/json"
	"fmt"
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
type DemoModel struct{}

// 编译期检查：DemoModel 满足 Eino 的 ToolCallingChatModel 接口。
var _ model.ToolCallingChatModel = (*DemoModel)(nil)

// NewDemoModel 创建演示模型。
func NewDemoModel() *DemoModel { return &DemoModel{} }

// WithTools 是接口要求的方法。演示模型知道所有工具的名字，不需要工具描述。
func (m *DemoModel) WithTools(_ []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

// Generate 根据对话内容决定下一步：调用工具，或者写最终答复。
func (m *DemoModel) Generate(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	question, toolResults := currentTurn(input)
	step := len(toolResults)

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
		if call := firstToolCall(question); call != nil {
			return schema.AssistantMessage("", []schema.ToolCall{*call}), nil
		}
		return schema.AssistantMessage(demoPrefix+
			"这个问题不需要查询现场数据，我是演示模型，无法给出真正的分析。"+
			"可以试试问：**最近一小时 CPU 使用率怎么样**、**磁盘还剩多少**、**有哪些服务器**、**磁盘满了怎么处理**。", nil), nil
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
	return schema.AssistantMessage(summarizeResults(toolResults)+reviewSnippets(input), nil), nil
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
