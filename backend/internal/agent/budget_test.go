package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// 知道模型上下文长度时，记忆和工具结果的预算按比例缩小；不知道时按配置。
func TestBudgetFor(t *testing.T) {
	cases := []struct {
		window, configured int
		share              float64
		want               int
	}{
		{0, 8000, 0.2, 8000},      // 不知道上下文长度：按配置
		{32768, 8000, 0.2, 6553},  // 32k 的 20% 比配置小
		{200000, 8000, 0.2, 8000}, // 上下文很长：仍按配置
		{16384, 60000, 0.4, 6553}, // 工具结果预算
		{16384, 0, 0.4, 6553},     // 配置为 0（不压缩）时也给一个上限，免得超出上下文
		{0, 0, 0.4, 0},            // 都不知道：不压缩
	}
	for _, c := range cases {
		got := ModelChoice{ContextWindow: c.window}.BudgetFor(c.configured, c.share)
		if got != c.want {
			t.Fatalf("上下文 %d、配置 %d、比例 %.1f：应为 %d，得到 %d", c.window, c.configured, c.share, c.want, got)
		}
	}
}

// scriptedBudgetModel 是测 token 上限用的假模型：报告的输入量 = 估算量（相当于估算很准），输出固定 100。
// 最后一条是“上限”提示时当作整理阶段性答复，记下收到的 MaxTokens。
type scriptedBudgetModel struct {
	calls     int
	maxTokens []int
	tools     int
}

func (m *scriptedBudgetModel) reply(input []*schema.Message, opts []model.Option) *schema.Message {
	m.calls++
	o := model.GetCommonOptions(nil, opts...)
	if o.MaxTokens != nil {
		m.maxTokens = append(m.maxTokens, *o.MaxTokens)
	}
	msg := schema.AssistantMessage("好的", nil)
	msg.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{
		PromptTokens: estimateMessages(input) + m.tools, CompletionTokens: 100}}
	return msg
}

func (m *scriptedBudgetModel) Generate(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	return m.reply(input, opts), nil
}

func (m *scriptedBudgetModel) Stream(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg := m.reply(input, opts)
	// 用量只在最后一块里，和多数厂商的流式接口一样
	usage := msg.ResponseMeta
	msg.ResponseMeta = nil
	return schema.StreamReaderFromArray([]*schema.Message{msg, {Role: schema.Assistant, ResponseMeta: usage}}), nil
}

func (m *scriptedBudgetModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

// 模拟 Agent 的循环：每轮带上前面全部内容再加一段工具结果。调用前检查要在超过上限之前拦下，
// 累计用量加上最后整理答复的预留都不超过上限（早先只按上一轮用量估，实测 1.2 万的上限用到过 13179）。
func TestBudgetGuardStopsBeforeExceeding(t *testing.T) {
	// 上限要放得下两轮：每轮的输入、思考型模型的输出预留，再加最后整理答复的预留（正文 + 思考余量）。
	const budget = 40000
	for _, streaming := range []bool{false, true} {
		inner := &scriptedBudgetModel{}
		guard := newBudgetGuard(budget)
		var m model.ToolCallingChatModel = &budgetModel{inner: inner, guard: guard}
		toolInfo := &schema.ToolInfo{Name: "query_logs", Desc: strings.Repeat("查询日志的说明", 50)}
		m, _ = m.WithTools([]*schema.ToolInfo{toolInfo})
		inner.tools = estimateTools([]*schema.ToolInfo{toolInfo})

		input := []*schema.Message{schema.SystemMessage(strings.Repeat("系统提示", 1000)), schema.UserMessage("web-01 为什么报错？")}
		refused := false
		for i := 0; i < 20; i++ {
			var err error
			if streaming {
				var sr *schema.StreamReader[*schema.Message]
				sr, err = m.Stream(context.Background(), input)
				if err == nil {
					for {
						if _, e := sr.Recv(); e != nil {
							break
						}
					}
				}
			} else {
				_, err = m.Generate(context.Background(), input)
			}
			if err != nil {
				if !errors.Is(err, errTokenBudget) {
					t.Fatalf("应返回 errTokenBudget，得到 %v", err)
				}
				refused = true
				break
			}
			call := schema.ToolCall{ID: fmt.Sprint(i), Function: schema.FunctionCall{Name: "query_logs", Arguments: `{"labels":{"host":"web-01"}}`}}
			input = append(input, schema.AssistantMessage("", []schema.ToolCall{call}),
				schema.ToolMessage(strings.Repeat("日志结果", 300), fmt.Sprint(i)))
		}
		if !refused {
			t.Fatalf("streaming=%v：应在超过上限前拦下", streaming)
		}
		used := guard.Used()
		if room := budget - used - guard.EstimateInput(input); used > budget || room < minAnswerOutput {
			t.Fatalf("streaming=%v：拦下时应留够整理答复的额度，已用 %d、剩 %d", streaming, used, room)
		}
		if inner.calls < 2 {
			t.Fatalf("streaming=%v：额度够两轮时不该第一轮后就停，调用了 %d 次", streaming, inner.calls)
		}
	}
}

// 整理阶段性答复：额度够时限制输出长度后调用模型；不够时不调用模型，直接列出已查到的结果。
func TestPartialAnswerRespectsBudget(t *testing.T) {
	records := []toolRecord{{label: "查询日志", content: `{"evidence_ids":["E1"],"status":"ok","summary":"共 12 行，错误 3 行"}`}}
	messages := []*schema.Message{schema.UserMessage("web-01 为什么报错？")}
	sink := func(event.Event) {}
	r := &Runner{}

	inner := &scriptedBudgetModel{}
	guard := newBudgetGuard(20000)
	guard.used = 5000
	answer, err := r.partialAnswer(context.Background(), inner, "说明", messages, records, 0, "token 上限（20000）", sink, &Usage{}, guard)
	if err != nil || inner.calls != 1 || len(inner.maxTokens) != 1 || inner.maxTokens[0] != maxAnswerOutput+answerThinkingRoom {
		t.Fatalf("额度够时应调用一次模型并限制输出为 %d：calls=%d max=%v err=%v", maxAnswerOutput+answerThinkingRoom, inner.calls, inner.maxTokens, err)
	}
	if !strings.HasPrefix(answer, PartialPrefix) {
		t.Fatalf("阶段性答复应以提示开头：%q", answer)
	}

	inner = &scriptedBudgetModel{}
	guard = newBudgetGuard(20000)
	guard.used = 19900
	answer, err = r.partialAnswer(context.Background(), inner, "说明", messages, records, 0, "token 上限（20000）", sink, &Usage{}, guard)
	if err != nil || inner.calls != 0 {
		t.Fatalf("额度不够时不应调用模型：calls=%d err=%v", inner.calls, err)
	}
	if !strings.Contains(answer, "共 12 行，错误 3 行 [E1]") || !strings.Contains(answer, "未经模型分析") {
		t.Fatalf("应直接列出查到的结果和编号：%q", answer)
	}

	// 每次调用的输入就要 1.5 万：列出结果后还要说清楚建议调到多少（按“查 5 步再整理答复”估，向上取整到万）
	inner = &scriptedBudgetModel{}
	guard = newBudgetGuard(20000)
	guard.used, guard.lastPrompt = 19900, 15000
	answer, _ = r.partialAnswer(context.Background(), inner, "说明", messages, records, 0, "token 上限（20000）", sink, &Usage{}, guard)
	if inner.calls != 0 || !strings.Contains(answer, "约 15000 token") || !strings.Contains(answer, "建议把上限调到 110000 以上") {
		t.Fatalf("列出结果时应附上建议的上限：%q", answer)
	}
}

// Eino 每次调用模型都用 model.WithTools 选项传工具：第一次的估算要算上工具定义；之后多带了工具（挑工具时加载了新的），
// 增加的工具定义也要算进下一次的估算。没带选项时沿用 WithTools 记下的。
func TestBudgetGuardCountsToolsFromCallOptions(t *testing.T) {
	small := &schema.ToolInfo{Name: "query_logs", Desc: "查日志"}
	big := &schema.ToolInfo{Name: "mcp_k8s__pods_get", Desc: strings.Repeat("读取 Pod 的完整定义", 100)}
	if got := toolsIn(nil); got != -1 {
		t.Fatalf("没带工具选项时应返回 -1，得到 %d", got)
	}
	g := newBudgetGuard(100000)
	input := []*schema.Message{schema.SystemMessage("系统提示"), schema.UserMessage("db01 为什么报警？")}
	if _, err := g.before(input, toolsIn([]model.Option{model.WithTools([]*schema.ToolInfo{small})})); err != nil {
		t.Fatal(err)
	}
	if want := estimateMessages(input) + estimateTools([]*schema.ToolInfo{small}); g.lastEstimate != want {
		t.Fatalf("第一次的估算应含工具定义：应为 %d，得到 %d", want, g.lastEstimate)
	}
	g.record(&schema.TokenUsage{PromptTokens: g.lastEstimate, CompletionTokens: 100}, false, false)

	call := schema.ToolCall{ID: "1", Function: schema.FunctionCall{Name: "query_logs", Arguments: `{}`}}
	input = append(input, schema.AssistantMessage("", []schema.ToolCall{call}), schema.ToolMessage("共 3 行", "1"))
	both := []*schema.ToolInfo{small, big}
	if _, err := g.before(input, toolsIn([]model.Option{model.WithTools(both)})); err != nil {
		t.Fatal(err)
	}
	if want := estimateMessages(input) + estimateTools(both); g.lastEstimate != want {
		t.Fatalf("记下的估算应按这一次带的工具算：应为 %d，得到 %d", want, g.lastEstimate)
	}
	added := estimateTools(both) - estimateTools([]*schema.ToolInfo{small})
	g.record(&schema.TokenUsage{PromptTokens: g.lastEstimate, CompletionTokens: 100}, false, false)
	g.tools = estimateTools([]*schema.ToolInfo{small}) // 下一次又只带一个工具：工具定义减少，估算跟着减少
	if got, want := g.estimateInput(input), g.lastPrompt-added; got != want {
		t.Fatalf("工具变少时估算应减掉少带的那部分：应为 %d，得到 %d", want, got)
	}
}
