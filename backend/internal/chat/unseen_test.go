package chat

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// 提问的人不在页面上时告诉他一声（unseen.go）：只管故障、任务运行页里的对话；他在看、点了停止都不说。

// unseenLog 记下对话服务说了哪些“没看到的事”。
type unseenLog struct {
	mu   sync.Mutex
	list []Unseen
}

func (l *unseenLog) hook(_ context.Context, u Unseen) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = append(l.list, u)
}

func (l *unseenLog) all() []Unseen {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.list)
}

func TestAskerAwayIsTold(t *testing.T) {
	other := Actor{UserID: 2, Name: "lisi", CanStopSystem: true} // 能停止别人回答的管理员也一样
	cases := []struct {
		name string
		kind string
		// during 在回答进行中执行，决定答完时谁在看
		during func(t *testing.T, env *testEnv, id uint)
		want   bool
	}{
		{"故障页，问完就走开", KindIncident, nil, true},
		{"任务运行页，问完就走开", KindTask, nil, true},
		{"普通会话在侧栏里看得到，不提醒", KindChat, nil, false},
		{"提问的人还在看", KindIncident, func(t *testing.T, env *testEnv, id uint) { watch(t, env, env.actor, id) }, false},
		{"看了一眼又走开", KindIncident, func(t *testing.T, env *testEnv, id uint) { watch(t, env, env.actor, id)() }, true},
		{"只有别人在看，照样提醒提问的人", KindIncident, func(t *testing.T, env *testEnv, id uint) { watch(t, env, other, id) }, true},
		{"点了停止", KindIncident, func(t *testing.T, env *testEnv, id uint) {
			if err := env.service.Stop(context.Background(), env.actor, id); err != nil {
				t.Fatal(err)
			}
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newTestEnv(t, false)
			m := env.useBlocking(0)
			var told unseenLog
			env.service.SetUnseenHook(told.hook)
			ctx := context.Background()
			var conv *Conversation
			switch c.kind {
			case KindIncident:
				conv, _ = env.service.CreateIncidentConversation(ctx, env.scope, "故障 #3")
			case KindTask:
				conv, _ = env.service.CreateTaskConversation(ctx, env.scope, "每日巡检", nil)
			default:
				conv, _ = env.service.CreateConversation(ctx, env.actor, env.scope, "")
			}
			if _, err := env.service.StartTurn(ctx, env.actor, conv.ID, "现在恢复了吗？"); err != nil {
				t.Fatal(err)
			}
			<-m.started
			if c.during != nil {
				c.during(t, env, conv.ID)
			}
			close(m.release)
			waitIdle(t, env.service, conv.ID)
			env.service.turns.wg.Wait()

			got := told.all()
			if !c.want {
				if len(got) != 0 {
					t.Fatalf("不该提醒：%+v", got)
				}
				return
			}
			want := Unseen{ConversationID: conv.ID, Kind: c.kind, User: "zhangsan", Answer: "好了。"}
			if len(got) != 1 || got[0] != want {
				t.Fatalf("应提醒提问的人一次：%+v，想要 %+v", got, want)
			}
		})
	}
}

// watch 让 a 打开页面看这一轮的进度，返回“关掉页面”。
func watch(t *testing.T, env *testEnv, a Actor, id uint) func() {
	t.Helper()
	_, _, leave, err := env.service.Subscribe(context.Background(), a, id)
	if err != nil {
		t.Fatal(err)
	}
	return leave
}

// 自动调查不走提醒的钩子（故障服务自己通知），但答复上记着答完那一刻谁在看：点了“重新调查”又一直看着的人不用再提醒。
func TestReplyKnowsWhoWasWatching(t *testing.T) {
	env := newTestEnv(t, false)
	m := env.useBlocking(0)
	var told unseenLog
	env.service.SetUnseenHook(told.hook)
	ctx := context.Background()
	conv, _ := env.service.CreateIncidentConversation(ctx, env.scope, "故障 #3")
	done := make(chan *Message, 1)
	go func() {
		reply, _ := env.service.AskWithLimits(ctx, conv.ID, "查一下", nil, agent.Limits{MaxIterations: 3, MaxTokens: 1000})
		done <- reply
	}()
	<-m.started
	watch(t, env, env.actor, conv.ID)
	watch(t, env, Actor{UserID: 2, Name: "lisi"}, conv.ID)()
	close(m.release)
	reply := <-done
	if reply == nil || !slices.Equal(reply.SeenBy, []string{"zhangsan"}) {
		t.Fatalf("答完时只有 zhangsan 在看：%+v", reply)
	}
	if got := told.all(); len(got) != 0 {
		t.Fatalf("自动调查不该走提问人的提醒：%+v", got)
	}
}

// gatedCard 发完询问卡片先停住（asked），放行（release）以后才接着等回答：用来在“发了卡片”和“整轮停下来等”之间走开。
type gatedCard struct {
	cardScript
	asked, release chan struct{}
}

func (m gatedCard) WithTools(_ []*schema.ToolInfo) (model.ToolCallingChatModel, error) { return m, nil }

func (m gatedCard) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	if input[len(input)-1].Role == schema.Tool {
		select {
		case m.asked <- struct{}{}:
		default:
		}
		select {
		case <-m.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return m.cardScript.Generate(ctx, input, opts...)
}

func (m gatedCard) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

// 询问卡片在等回答而提问的人不在：发出来时就提醒；发的时候他在、没点就走开的，整轮停下来等人时提醒。每张卡片只说一次。
func TestAskerAwayIsToldAboutCard(t *testing.T) {
	for _, watching := range []bool{false, true} {
		env := newTestEnv(t, false)
		env.service.SetTeamSettings(TeamSettings{Enabled: true})
		m := gatedCard{asked: make(chan struct{}, 1), release: make(chan struct{})}
		env.service.runner = agent.NewRunner(agent.FixedModel(m, "card"), false)
		var told unseenLog
		env.service.SetUnseenHook(told.hook)
		ctx := context.Background()
		conv, _ := env.service.CreateIncidentConversation(ctx, env.scope, "故障 #3")
		leave := func() {}
		var err error
		if watching {
			_, _, leave, err = env.service.StartAndSubscribe(ctx, env.actor, conv.ID, "帮我查一下", AskOptions{})
		} else {
			_, err = env.service.StartTurn(ctx, env.actor, conv.ID, "帮我查一下")
		}
		if err != nil {
			t.Fatal(err)
		}
		<-m.asked
		if got := told.all(); watching && len(got) != 0 {
			t.Fatalf("他在看，发卡片时不该提醒：%+v", got)
		} else if !watching && len(got) != 1 {
			t.Fatalf("他不在，发出卡片时就该提醒：%+v", got)
		}
		leave()
		close(m.release)
		live := env.service.turns.local(conv.ID)
		deadline := time.Now().Add(10 * time.Second)
		for !slices.ContainsFunc(live.activitySnapshot(), func(a event.Activity) bool { return a.ID == "card-wait" }) {
			if time.Now().After(deadline) {
				t.Fatal("别的都干完了，应停下来等卡片")
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond) // 停下来的提示先发、再看人在不在
		want := Unseen{ConversationID: conv.ID, Kind: KindIncident, User: "zhangsan", Question: "查哪台？"}
		if got := told.all(); len(got) != 1 || got[0] != want {
			t.Fatalf("在看=%v：一张卡片应只提醒一次：%+v", watching, got)
		}
		if err := env.service.Stop(ctx, env.actor, conv.ID); err != nil {
			t.Fatal(err)
		}
		waitIdle(t, env.service, conv.ID)
		env.service.turns.wg.Wait()
	}
}
