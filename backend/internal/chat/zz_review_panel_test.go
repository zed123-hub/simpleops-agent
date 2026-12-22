package chat

// 独立安全审查（子 Agent 名册、置顶、不看 token 上限派活）写的反例测试，照“应该怎样”写，不调用真实模型：
// 任务、故障自动调查的 token 上限可以留空以后，“有没有人看着”和上限要彻底分开——
// 走 AskWithLimits 的回答一项上限都不给、而且有能停止它的人正开着页面看，也照样是“没人看着”：
// 子 Agent 按 6 步、两批写提示词，主管拿不到询问卡片。

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
)

// panelScript：主管等 gate 放行后派一个子 Agent，子 Agent 查一次就交报告；记下各自的系统提示词和主管带的工具。
type panelScript struct {
	gate   chan struct{}
	mu     sync.Mutex
	calls  map[string]int
	system map[string]string
	tools  map[string][]string
}

func (m *panelScript) WithTools(_ []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func (m *panelScript) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

func (m *panelScript) Generate(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	role := "main"
	if s := subRole.FindStringSubmatch(input[0].Content); s != nil {
		role = s[1]
	}
	var names []string
	for _, info := range model.GetCommonOptions(&model.Options{}, opts...).Tools {
		names = append(names, info.Name)
	}
	m.mu.Lock()
	m.calls[role]++
	n := m.calls[role]
	if _, ok := m.system[role]; !ok {
		m.system[role] = input[0].Content
	}
	if len(names) > 0 {
		m.tools[role] = names
	}
	m.mu.Unlock()
	has := func(part string) bool {
		for _, msg := range input {
			if strings.Contains(msg.Content, part) {
				return true
			}
		}
		return false
	}
	toolCall := func(name, args string) *schema.Message {
		return schema.AssistantMessage("", []schema.ToolCall{{ID: fmt.Sprintf("%s-%d", role, n),
			Type: "function", Function: schema.FunctionCall{Name: name, Arguments: args}}})
	}
	if role != "main" {
		if n == 1 {
			return toolCall(tools.NameListResources, `{}`), nil
		}
		return schema.AssistantMessage("机器清单查到了 [E1]。", nil), nil
	}
	if n == 1 {
		<-m.gate // 等有人打开页面看了再派
		return toolCall(agent.NameDispatchAgent, `{"title":"列机器","goal":"列出机器"}`), nil
	}
	if has("交了报告") || n > 20 {
		return schema.AssistantMessage("机器见清单 [E1]。", nil), nil
	}
	return toolCall(agent.NameWaitAgents, `{"seconds":10}`), nil
}

func TestPanelReviewBackgroundWithViewerStaysUnattended(t *testing.T) {
	env := newTestEnv(t, false)
	env.service.SetTeamSettings(TeamSettings{Enabled: true})
	m := &panelScript{gate: make(chan struct{}), calls: map[string]int{}, system: map[string]string{}, tools: map[string][]string{}}
	env.service.turns.wg.Wait()
	env.service.runner = agent.NewRunner(agent.FixedModel(m, "script"), false)
	ctx := context.Background()
	conv, err := env.service.CreateIncidentConversation(ctx, env.scope, "故障 #9")
	if err != nil {
		t.Fatal(err)
	}
	// 运维开着故障页看这次自动调查（能停止它，算“能停的人在看”），看上了再让主管派活，一直看到答完
	viewer := env.actor
	viewer.CanStopSystem = true
	watching := make(chan error, 1)
	go func() {
		defer close(m.gate)
		for deadline := time.Now().Add(10 * time.Second); env.service.turns.local(conv.ID) == nil && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
		_, _, _, err := env.service.Subscribe(ctx, viewer, conv.ID)
		watching <- err
	}()
	// 一项上限都不给（任务的 token 留空、轮数这里也不给）
	reply, err := env.service.AskWithLimits(ctx, conv.ID, "巡检一下", (&eventLog{}).sink, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-watching; err != nil {
		t.Fatalf("应能订阅这次自动调查：%v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sub := m.system["A1"]
	if sub == "" {
		t.Fatalf("应派出子 Agent：%q", reply.Content)
	}
	if !strings.Contains(sub, "最多 6 步") || strings.Contains(sub, "步数不设死") {
		t.Fatalf("没人看着的回答里，子 Agent 应按 6 步写提示词（有人开着页面看也一样）：%.400q", sub)
	}
	if main := m.system["main"]; strings.Contains(main, "派几批不设死") || !strings.Contains(main, "整轮最多派 2 批") {
		t.Fatalf("主管的提示词应写死两批：%.600q", main)
	}
	for _, name := range m.tools["main"] {
		if name == agent.NameAskUser {
			t.Fatalf("没人看着的回答不该给主管询问卡片：%v", m.tools["main"])
		}
	}
}
