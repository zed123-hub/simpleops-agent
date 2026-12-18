package agent

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// 本文件是“单次长调查”的上下文压缩：一次回答连续调用很多工具时，工具结果在上下文里只增不减，
// 查得久了会超过模型的上下文长度，也让每次调用模型都很贵。
//
// 做法：每次调用模型之前（Eino 的 BeforeModelRewriteState 钩子）估算全部工具结果的长度，
// 超过预算就把较早的工具结果换成它自己的摘要（状态、一句话摘要、证据编号），最近几次的保留原文。
// 证据记录器里的原始结果不受影响，答复下面的“来源”照常完整；模型需要细节时会重新调用工具。

// 压缩时保留原文的最近几次工具结果。
const keepRecentToolResults = 4

// compactedNote 是压缩后的工具结果里给模型的说明（prompts/agent/compacted-note.md）。
// 它也是“压缩过”的记号：结果里已经有这句话的不再压缩。
var compactedNote = prompts.Text("agent/compacted-note.md")

// toolResultCompactor 是压缩工具结果的 Eino 中间件。
type toolResultCompactor struct {
	*adk.BaseChatModelAgentMiddleware
	budget    int       // 工具结果总量的预算（估算 token）
	onCompact func(int) // 压缩了几条时回调（写日志、推送提示），可以为 nil
}

// newToolResultCompactor 创建中间件；budget <= 0 时返回 nil（不压缩）。
func newToolResultCompactor(budget int, onCompact func(int)) adk.ChatModelAgentMiddleware {
	if budget <= 0 {
		return nil
	}
	return &toolResultCompactor{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}, budget: budget, onCompact: onCompact}
}

// BeforeModelRewriteState 在每次调用模型前检查工具结果的总长度，超过预算就压缩较早的。
func (c *toolResultCompactor) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState,
	_ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	var toolIdx []int
	total := 0
	for i, m := range state.Messages {
		if m.Role == schema.Tool {
			toolIdx = append(toolIdx, i)
			total += EstimateTokens(m.Content)
		}
	}
	if total <= c.budget || len(toolIdx) <= keepRecentToolResults {
		return ctx, state, nil
	}
	// 压到预算的 7 成以下，留出余量，免得下一次调用又要压缩。
	target := c.budget * 7 / 10
	compacted := 0
	messages := append([]*schema.Message(nil), state.Messages...)
	for _, i := range toolIdx[:len(toolIdx)-keepRecentToolResults] {
		if total <= target {
			break
		}
		old := messages[i]
		if strings.Contains(old.Content, compactedNote) {
			continue
		}
		short := compactToolResult(old.Content)
		copied := *old // 复制一份再改：原消息可能被别处引用
		copied.Content = short
		messages[i] = &copied
		total -= EstimateTokens(old.Content) - EstimateTokens(short)
		compacted++
	}
	if compacted > 0 && c.onCompact != nil {
		c.onCompact(compacted)
	}
	next := *state
	next.Messages = messages
	return ctx, &next, nil
}

// compactToolResult 把一次工具结果换成它的摘要：状态、一句话摘要、证据编号。
func compactToolResult(content string) string {
	var out tools.Output
	_ = json.Unmarshal([]byte(content), &out) // 解析失败时字段为空，照样给出说明
	short := map[string]any{
		"status":       out.Status,
		"summary":      out.Summary,
		"evidence_ids": out.EvidenceIDs,
		"note":         compactedNote,
	}
	b, _ := json.Marshal(short)
	return string(b)
}
