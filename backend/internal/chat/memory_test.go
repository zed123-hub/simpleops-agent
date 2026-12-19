package chat

import (
	"context"
	"math"
	"strings"
	"sync"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// summaryModel 是生成摘要用的假模型：收到摘要请求时返回固定的摘要，其它时候直接回答。
type summaryModel struct {
	mu      sync.Mutex
	prompts []string // 收到的摘要请求
}

func (m *summaryModel) WithTools(_ []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func (m *summaryModel) Generate(_ context.Context, input []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	last := input[len(input)-1].Content
	if strings.Contains(last, "合并成一份新的摘要") {
		m.mu.Lock()
		m.prompts = append(m.prompts, last)
		m.mu.Unlock()
		return schema.AssistantMessage("- 用户在排查 vm-01 的磁盘：截至 10:20，/var 使用率 92%。", nil), nil
	}
	return schema.AssistantMessage(strings.Repeat("答", 300), nil), nil
}

func (m *summaryModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

func TestPickFold(t *testing.T) {
	msgs := func(roles ...string) []Message {
		var out []Message
		for i, r := range roles {
			out = append(out, Message{ID: uint(i + 1), Role: r, Content: strings.Repeat("字", 100)})
		}
		return out
	}
	// 总量没超过预算：不压缩。
	if got := pickFold(msgs("user", "assistant"), 1000); got != nil {
		t.Fatalf("没超预算不应压缩，得到 %d 条", len(got))
	}
	// 6 条共 600，预算 400：压到 240 以下 → 至少挑 4 条；切分点要落在用户消息之前，并至少留最近一问一答。
	got := pickFold(msgs("user", "assistant", "user", "assistant", "user", "assistant"), 400)
	if len(got) != 4 || got[len(got)-1].Role != "assistant" {
		t.Fatalf("应压缩前 4 条（到一条答复为止），得到 %d 条", len(got))
	}
	// 只有一问一答但很长：不压缩（至少留最近一问一答）。
	if got := pickFold(msgs("user", "assistant"), 10); got != nil {
		t.Fatalf("只有一问一答时不压缩，得到 %d 条", len(got))
	}
}

// 会话变长后，较早的消息在回答结束后压缩进摘要；下一轮发给模型的是“摘要 + 最近的原话”。
func TestMemoryFoldsOldMessages(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	m := &summaryModel{}
	env.service.runner = agent.NewRunner(agent.FixedModel(m, "summary"), false)
	env.service.memory = MemoryConfig{RecentTokens: 700, SummaryChars: 300}
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")

	for i := 0; i < 3; i++ { // 每轮约 300 多 token，三轮后超过 700
		if _, err := env.service.Ask(ctx, env.actor, conv.ID, "看看 vm-01 的磁盘", func(event.Event) {}); err != nil {
			t.Fatal(err)
		}
		env.service.turns.wg.Wait() // 等后台的摘要任务
	}
	m.mu.Lock()
	prompts := len(m.prompts)
	m.mu.Unlock()
	if prompts == 0 {
		t.Fatal("超过预算后应生成摘要")
	}
	transcript, _ := env.service.ListMessages(ctx, env.actor, conv.ID)
	if transcript.Memory == nil || transcript.Memory.Folded == 0 || !strings.Contains(transcript.Memory.Summary, "/var 使用率 92%") {
		t.Fatalf("应保存摘要，得到 %+v", transcript.Memory)
	}
	if len(transcript.Messages) != 6 {
		t.Fatalf("原消息一条都不删，应还有 6 条，得到 %d", len(transcript.Messages))
	}

	reloaded, _ := env.service.getConversation(ctx, conv.ID)
	prompt, history, err := env.service.memoryContext(ctx, reloaded, math.MaxInt32, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "较早内容的摘要") || !strings.Contains(prompt, "要重新查询") {
		t.Fatalf("系统提示词里应有摘要和“要重新查”的提醒，得到 %q", prompt)
	}
	if len(history) == 0 || history[0].Role != schema.User {
		t.Fatalf("最近的原话应从用户提问开始，得到 %+v", history)
	}
	for _, h := range history {
		if agent.EstimateTokens(h.Content) > 700 {
			t.Fatalf("单条历史不应超过预算")
		}
	}
}

// 最近的原话按 token 预算取，不再固定条数。
func TestMemoryWindowUsesTokenBudget(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	for i := 0; i < 10; i++ {
		env.service.db.Create(&Message{ConversationID: conv.ID, Role: RoleUser, Content: strings.Repeat("问", 100)})
		env.service.db.Create(&Message{ConversationID: conv.ID, Role: RoleAssistant, Content: strings.Repeat("答", 100)})
	}
	env.service.memory = MemoryConfig{RecentTokens: 450, SummaryChars: 300}
	_, history, _ := env.service.memoryContext(ctx, conv, math.MaxInt32, nil, 0)
	if len(history) != 4 || history[0].Role != schema.User {
		t.Fatalf("预算 450、每条 100 时应带最近 4 条（从提问开始），得到 %d 条", len(history))
	}
}

// 无人值守的回答用更小的压缩门槛；有人看着的照旧；关掉压缩（0）时两边都不压缩。
func TestToolResultTokensForUnattended(t *testing.T) {
	cases := []struct {
		configured, unattended int
		wantWatched, wantAlone int
	}{
		{60000, 20000, 60000, 20000},
		{15000, 20000, 15000, 15000}, // 配置的本来就更小：用配置的
		{60000, 0, 60000, 60000},     // 不另设
		{0, 20000, 0, 0},             // 关掉压缩
	}
	for _, c := range cases {
		s := &Service{opts: Options{ToolResultTokens: c.configured, UnattendedToolResultTokens: c.unattended}}
		if got := s.toolResultTokens(false); got != c.wantWatched {
			t.Errorf("%+v 有人看着：%d", c, got)
		}
		if got := s.toolResultTokens(true); got != c.wantAlone {
			t.Errorf("%+v 无人值守：%d", c, got)
		}
	}
}
