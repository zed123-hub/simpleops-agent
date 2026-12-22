package agent

import (
	"context"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
)

// 本文件估算“输出读到一半断掉”的那次模型调用用了多少 token。
//
// 厂商（OpenAI 兼容接口）把用量放在流式输出的最后一块里。读到一半断了（网络断开、长时间没有输出被掐断），
// 这块就收不到，以前这次调用的 token 一个都不记。可请求已经发出去了，模型也已经在想、在写，厂商照样计费，
// 用量页上的数就比账单少。
//
// 现在按“这次发出去的内容”（系统提示词 + 历史 + 本轮已经查到的结果 + 工具说明）估输入，按已经收到的部分
// （思考过程、文字、工具调用）估输出，记进用量，并单独记下估算了多少（Usage.EstimatedTokens），用量页上写明“含估算”。
// 估算方法和 token 上限检查用的一样（budget.go 的 estimateText，故意偏大一点）。
// 请求根本没发出去或者一开始就被拒（连不上、401、429 重试用完）不算，那种不计费。

// AddEstimated 记一次拿不到厂商用量、只能估算的调用。
func (u *Usage) AddEstimated(input, output int) {
	u.Calls++
	u.InputTokens += input
	u.OutputTokens += output
	u.EstimatedTokens += input + output
}

// addEstimatedQuery 和 AddEstimated 一样，断掉的是查询模型的调用时用，同时记在它名下。
func (u *Usage) addEstimatedQuery(input, output int) {
	u.AddEstimated(input, output)
	u.Query.Calls++
	u.Query.InputTokens += input
	u.Query.OutputTokens += output
	u.Query.EstimatedTokens += input + output
}

// addBroken 记一次输出读到一半断掉的调用：收到的部分里已经带着厂商的用量（断在最后）就用它，否则估算。
// query 为 true 表示断掉的是查询模型的调用。token 上限那边由 budgetModel 自己记（budget.go 的 recordBroken），这里只管用量页。
func (u *Usage) addBroken(ctx context.Context, instruction string, input []*schema.Message, tools []tool.BaseTool, partial *schema.Message, query bool) {
	if reportsUsage(partial) {
		markQueryIf(partial, query)
		u.Add(partial)
		return
	}
	in, out := failedCallTokens(ctx, instruction, input, tools, partial)
	if query {
		u.addEstimatedQuery(in, out)
		return
	}
	u.AddEstimated(in, out)
}

// reportsUsage 判断一次输出（或者一段）里有没有厂商报告的用量。
func reportsUsage(msg *schema.Message) bool {
	return msg != nil && msg.ResponseMeta != nil && msg.ResponseMeta.Usage != nil
}

// failedCallTokens 估算一次断掉的调用：input 是这次发给模型的消息（不含系统提示词），partial 是已经收到的部分（可能为 nil）。
func failedCallTokens(ctx context.Context, instruction string, input []*schema.Message, tools []tool.BaseTool, partial *schema.Message) (int, int) {
	in := estimateText(instruction) + estimateMessages(input) + estimateTools(toolInfos(ctx, tools))
	out := 0
	if partial != nil {
		out = estimateMessages([]*schema.Message{partial})
	}
	return in, out
}

// toolInfos 取工具说明（给模型看的名字、说明、参数），取不到的跳过。
func toolInfos(ctx context.Context, tools []tool.BaseTool) []*schema.ToolInfo {
	infos := make([]*schema.ToolInfo, 0, len(tools))
	for _, t := range tools {
		if info, err := t.Info(ctx); err == nil {
			infos = append(infos, info)
		}
	}
	return infos
}
