package chat

import (
	"context"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// slowThinker 先输出一段思考过程、想 think 这么久，再写答复（模拟 GLM-5.3 这类思考型模型）。
type slowThinker struct{ think time.Duration }

func (m *slowThinker) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func (m *slowThinker) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	return schema.AssistantMessage("测试只用流式", nil), nil
}

func (m *slowThinker) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	sr, sw := schema.Pipe[*schema.Message](2)
	go func() {
		defer sw.Close()
		sw.Send(&schema.Message{Role: schema.Assistant, ReasoningContent: "先想想……"}, nil)
		time.Sleep(m.think)
		sw.Send(&schema.Message{Role: schema.Assistant, Content: "一切正常。"}, nil)
	}()
	return sr, nil
}

// 思考时长存进答复、放进 done 事件，回看历史时也在（页面据此显示“思考了 N 秒”）。
func TestReplyKeepsThinkingDuration(t *testing.T) {
	env := newTestEnv(t, true)
	env.service.runner = agent.NewRunner(agent.FixedModel(&slowThinker{think: 50 * time.Millisecond}, "thinker"), true)
	ctx := context.Background()
	conv, err := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	if err != nil {
		t.Fatal(err)
	}
	log := &eventLog{}
	reply, err := env.service.Ask(ctx, env.actor, conv.ID, "系统正常吗", log.sink)
	if err != nil {
		t.Fatal(err)
	}
	if reply.ThinkingMS < 50 {
		t.Fatalf("答复应记下思考了多久（至少 50ms）：%d", reply.ThinkingMS)
	}
	var done event.Done
	var perCall int64
	for _, e := range log.events {
		switch d := e.Data.(type) {
		case event.Done:
			done = d
		case event.ThinkingDone:
			perCall += d.DurationMS
		}
	}
	if done.ThinkingMS != reply.ThinkingMS || perCall != reply.ThinkingMS {
		t.Fatalf("done 事件、thinking_done 合计和答复应一致：%d / %d / %d", done.ThinkingMS, perCall, reply.ThinkingMS)
	}
	transcript, err := env.service.ListMessages(ctx, env.actor, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := transcript.Messages[len(transcript.Messages)-1].ThinkingMS; got != reply.ThinkingMS {
		t.Fatalf("从数据库读回的思考时长不对：%d，应为 %d", got, reply.ThinkingMS)
	}
}

// 补发进度时每次调用的 thinking_done 都要在（页面把它们加起来），thinking 只留最近一条。
func TestReplayKeepsEveryThinkingDone(t *testing.T) {
	lt := &liveTurn{subs: map[chan event.Event]bool{}}
	for _, ms := range []int64{1200, 3400} {
		lt.publish(event.Event{Type: event.TypeThinking, Data: struct{}{}})
		lt.publish(event.Event{Type: event.TypeThinkingDone, Data: event.ThinkingDone{DurationMS: ms}})
		lt.publish(event.Event{Type: event.TypeToolStart, Data: event.ToolStart{CallID: "c"}})
	}
	var thinking, total int64
	for _, e := range lt.log {
		switch e.Type {
		case event.TypeThinking:
			thinking++
		case event.TypeThinkingDone:
			total += e.Data.(event.ThinkingDone).DurationMS
		}
	}
	if thinking != 1 || total != 4600 {
		t.Fatalf("补发记录不对：thinking %d 条、thinking_done 合计 %d", thinking, total)
	}
}

// 重新打开页面补发进度时，每条事件带着“过去了多久”，页面上的“模型正在思考 N 秒”接着原来的时间算。
func TestReplayCarriesHowLongAgo(t *testing.T) {
	lt := &liveTurn{subs: map[chan event.Event]bool{}}
	lt.publish(event.Event{Type: event.TypeStarted, Data: event.Started{}, At: time.Now().Add(-90 * time.Second)})
	lt.publish(event.Event{Type: event.TypeThinking, Data: struct{}{}, At: time.Now().Add(-80 * time.Second)})
	lt.publish(event.Event{Type: event.TypeToolStart, Data: event.ToolStart{CallID: "c"}}) // 没写时间：登记时记下当前时间
	snapshot, _, unsubscribe, err := lt.subscribe("ops-li", true)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	if len(snapshot) != 3 || snapshot[0].AgoMS < 89_000 || snapshot[1].AgoMS < 79_000 || snapshot[1].AgoMS > 85_000 || snapshot[2].AgoMS > 5_000 {
		t.Fatalf("补发的事件应带上过去了多久：%d %d %d", snapshot[0].AgoMS, snapshot[1].AgoMS, snapshot[2].AgoMS)
	}
}
