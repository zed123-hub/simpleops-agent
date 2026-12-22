package chat

import (
	"context"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/usage"
)

// usageModel 是会报告 token 用量的假模型：第 1 次调用 list_resources，第 2 次给出答复。
// 每次调用的用量分别是 输入 100/200、输出 10/20，一轮合计 输入 300、输出 30。
type usageModel struct{ calls int }

func (m *usageModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) { return m, nil }

func (m *usageModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	m.calls++
	var msg *schema.Message
	if m.calls == 1 {
		msg = schema.AssistantMessage("", []schema.ToolCall{{ID: "call_1", Type: "function",
			Function: schema.FunctionCall{Name: tools.NameListResources, Arguments: `{}`}}})
	} else {
		msg = schema.AssistantMessage("一共有 1 台主机。", nil)
	}
	msg.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{
		PromptTokens: 100 * m.calls, CompletionTokens: 10 * m.calls, TotalTokens: 110 * m.calls}}
	return msg, nil
}

func (m *usageModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

// twoModels 是有两个模型的 ModelSource：1 号是默认，2 号是会话可以选的另一个。
type twoModels struct{ first, second *usageModel }

func (s twoModels) Pick(id uint) agent.ModelChoice {
	if id == 2 {
		return agent.ModelChoice{ID: 2, Name: "备用", Provider: "厂商乙", Version: "model-b", Model: s.second}
	}
	return agent.ModelChoice{ID: 1, Name: "厂商甲 · model-a", Provider: "厂商甲", Version: "model-a", Model: s.first}
}

// 会话选了模型就用它；每轮的 token 用量记在答复上、推给页面，并记进用量表（删会话也不丢）。
func TestAskUsesConversationModelAndRecordsUsage(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	db := env.service.db
	usages := usage.NewService(db)
	env.service.settings = Settings{Usage: usages}
	source := twoModels{first: &usageModel{}, second: &usageModel{}}
	env.service.runner = agent.NewRunner(source, false)

	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	if _, err := env.service.SetConversationModel(ctx, env.actor, conv.ID, 2); err != nil {
		t.Fatal(err)
	}
	events := &eventLog{}
	reply, err := env.service.Ask(ctx, env.actor, conv.ID, "有哪些机器？", events.sink)
	if err != nil {
		t.Fatal(err)
	}
	if source.second.calls != 2 || source.first.calls != 0 {
		t.Fatalf("应该用会话选的 2 号模型，实际调用次数 1 号=%d 2 号=%d", source.first.calls, source.second.calls)
	}
	if reply.ModelID == nil || *reply.ModelID != 2 || reply.ModelName != "备用" ||
		reply.InputTokens != 300 || reply.OutputTokens != 30 {
		t.Fatalf("答复上应记下模型和用量，得到 model=%v %q tokens=%d/%d",
			reply.ModelID, reply.ModelName, reply.InputTokens, reply.OutputTokens)
	}
	var started event.Started
	var done event.Done
	for _, e := range events.events {
		switch data := e.Data.(type) {
		case event.Started:
			started = data
		case event.Done:
			done = data
		}
	}
	if started.ModelID != 2 || done.Model != "备用" || done.InputTokens != 300 || done.OutputTokens != 30 {
		t.Fatalf("started/done 事件应带模型和用量，得到 %+v / %+v", started, done)
	}

	// 删掉会话后，用量仍在；按“厂商 · 模型”汇总。
	if err := env.service.DeleteConversation(ctx, env.actor, conv.ID); err != nil {
		t.Fatal(err)
	}
	summary, err := usages.Summarize(ctx, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(summary.Models) != 1 || summary.Models[0].Label != "厂商乙 · model-b" ||
		summary.Models[0].InputTokens != 300 || summary.Models[0].OutputTokens != 30 ||
		summary.Models[0].Turns != 1 || summary.Models[0].Calls != 2 {
		t.Fatalf("用量汇总不对: %+v", summary)
	}

	// 选回默认模型、模型被删除后清掉会话上的选择。
	conv2, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	env.service.SetConversationModel(ctx, env.actor, conv2.ID, 2)
	if err := env.service.ForgetModel(ctx, 2); err != nil {
		t.Fatal(err)
	}
	got, _ := env.service.getConversation(ctx, conv2.ID)
	if got.ModelID != nil {
		t.Fatal("模型删除后，会话应改回跟随默认模型")
	}
}

// answerModel 每次都直接给出答复（输入 500、输出 50），当写结论的强模型。
type answerModel struct{ calls int }

func (m *answerModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func (m *answerModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	m.calls++
	msg := schema.AssistantMessage("强模型的结论：一共有 1 台主机。", nil)
	msg.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: 500, CompletionTokens: 50, TotalTokens: 550}}
	return msg, nil
}

func (m *answerModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, _ := m.Generate(ctx, input, opts...)
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

// queryModels 是设了查询模型的 ModelSource：1 号写结论，2 号是查询模型。
type queryModels struct {
	strong *answerModel
	fast   *usageModel
}

func (s queryModels) Pick(uint) agent.ModelChoice {
	return agent.ModelChoice{ID: 1, Name: "强模型", Provider: "厂商甲", Version: "model-a", Model: s.strong}
}

func (s queryModels) QueryChoice(answerID uint) agent.ModelChoice {
	if answerID == 2 {
		return agent.ModelChoice{}
	}
	return agent.ModelChoice{ID: 2, Name: "快模型", Provider: "厂商乙", Version: "model-b", Model: s.fast}
}

// 设了查询模型：查的那步用查询模型，结论由强模型写；用量表按两个模型分开记，答复上记两者合计。
func TestQueryModelSplitsUsage(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	usages := usage.NewService(env.service.db)
	env.service.settings = Settings{Usage: usages}
	source := queryModels{strong: &answerModel{}, fast: &usageModel{}}
	env.service.runner = agent.NewRunner(source, false)

	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	reply, err := env.service.Ask(ctx, env.actor, conv.ID, "有哪些机器？", (&eventLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Content != "强模型的结论：一共有 1 台主机。" {
		t.Fatalf("结论应由强模型写，得到 %q", reply.Content)
	}
	// 查询模型：第 1 次调工具（100/10），第 2 次写的答复没用上（200/20）；强模型写结论（500/50）
	if source.fast.calls != 2 || source.strong.calls != 1 {
		t.Fatalf("调用次数不对：查询模型 %d、强模型 %d", source.fast.calls, source.strong.calls)
	}
	if reply.ModelName != "强模型" || reply.InputTokens != 800 || reply.OutputTokens != 80 {
		t.Fatalf("答复上应记写结论的模型和两者合计用量：%q %d/%d", reply.ModelName, reply.InputTokens, reply.OutputTokens)
	}
	summary, err := usages.Summarize(ctx, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][3]int64{}
	for _, m := range summary.Models {
		got[m.Label] = [3]int64{m.InputTokens, m.OutputTokens, m.Calls}
	}
	if got["厂商甲 · model-a"] != [3]int64{500, 50, 1} || got["厂商乙 · model-b"] != [3]int64{300, 30, 2} || len(got) != 2 {
		t.Fatalf("用量应按两个模型分开记：%+v", got)
	}
}
