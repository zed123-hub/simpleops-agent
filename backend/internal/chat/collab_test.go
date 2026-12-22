package chat

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// 对话服务这一层的多 Agent 和人机协作验收条目：插话存成消息、回答卡片、运行记录存下来能看、到上限后“接着查”、
// 点进之前的子 Agent 说话会开一轮新的回答并重启它。Agent 内部的行为见 agent/team_test.go。

// 回答途中插话：存成一条用户消息（interjection），推给页面；主管带着这句话接着干（重写答复）。没在回答时不能插话。
func TestInterjectDuringTurn(t *testing.T) {
	env := newTestEnv(t, false)
	m := env.useBlocking(3)
	ctx := context.Background()
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	if _, err := env.service.Interject(ctx, env.actor, conv.ID, "补充一句"); !errors.Is(err, ErrNoLive) {
		t.Fatalf("没在回答时不能插话：%v", err)
	}
	if _, err := env.service.StartTurn(ctx, env.actor, conv.ID, "db01 为什么慢？"); err != nil {
		t.Fatal(err)
	}
	<-m.started
	msg, err := env.service.Interject(ctx, env.actor, conv.ID, "只看最近一小时")
	if err != nil {
		t.Fatal(err)
	}
	if !msg.Interjection || msg.Content != "只看最近一小时" || msg.AskedBy != "zhangsan" {
		t.Fatalf("插话应存成一条用户消息：%+v", msg)
	}
	close(m.release)
	second := <-m.started // 答复写完、发现有插话：带着它再问一次
	if !strings.Contains(second, "只看最近一小时") {
		t.Fatalf("主管应收到插话：%q", second)
	}
	waitIdle(t, env.service, conv.ID)
	msgs := listMsgs(t, env, conv.ID)
	if len(msgs) != 3 || !msgs[1].Interjection || msgs[2].Role != RoleAssistant {
		t.Fatalf("消息顺序应是 问题 → 插话 → 答复：%+v", msgs)
	}
}

// 答完存运行记录：主管节点、工具节点，证据编号是答复里的编号；之后的问题读不到别的会话的记录。
func TestTraceSavedAndReadable(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	reply, err := env.service.Ask(ctx, env.actor, conv.ID, "最近一小时 CPU 使用率怎么样？", (&eventLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := env.service.Trace(ctx, env.actor, conv.ID, reply.ID)
	if err != nil {
		t.Fatal(err)
	}
	var supervisor, toolNode bool
	for _, n := range tr.Nodes {
		if n.Kind == agent.TraceAgent && n.Agent == agent.MainAgent {
			supervisor = true
		}
		if n.Kind == agent.TraceTool && len(n.Evidence) > 0 && n.Evidence[0] == "E1" && len(n.Cited) == 1 {
			toolNode = true
		}
	}
	if !supervisor || !toolNode {
		t.Fatalf("运行记录应有主管节点和带证据编号的工具节点：%+v", tr.Nodes)
	}
	other := Actor{UserID: 2, Name: "lisi"}
	if _, err := env.service.Trace(ctx, other, conv.ID, reply.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("别人的会话的运行记录看不到：%v", err)
	}
}

// 到上限停下的答复显示“接着查”；点了以后从进度接着走：上次的结果直接拿来（不重查），主管知道上次查到哪了。
func TestContinueFromCheckpoint(t *testing.T) {
	env := newTestEnv(t, false)
	env.useModel(&loopModel{}, false, agent.Limits{MaxIterations: 2})
	ctx := context.Background()
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	first, err := env.service.Ask(ctx, env.actor, conv.ID, "demo-shop 里哪些 Pod 不正常？", (&eventLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Resumable {
		t.Fatalf("到上限停下的答复应能接着查：%+v", first)
	}
	// 上限调高（网页回答有人看着时不限）后点“接着查”
	rec := &promptCapture{inner: &loopModel{finishAfter: 1}}
	env.service.turns.wg.Wait() // 等上一轮的后台记忆压缩收尾，再换模型
	env.service.runner = agent.NewRunner(agent.FixedModel(rec, "loop"), false)
	env.service.limits = agent.Limits{}
	if _, err := env.service.StartTurn(ctx, env.actor, conv.ID, "接着查"); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, env.service, conv.ID)
	if strings.Contains(rec.system(), "接着上一轮的调查") {
		t.Fatal("没点“接着查”的普通追问不该带上一轮的进度")
	}

	// 再来一次：先让它停在上限，再点“接着查”
	env.service.turns.wg.Wait() // 等上一轮的后台记忆压缩收尾，再换模型
	env.useModel(&loopModel{}, false, agent.Limits{MaxIterations: 2})
	if _, err := env.service.Ask(ctx, env.actor, conv.ID, "再看看 Pod", (&eventLog{}).sink); err != nil {
		t.Fatal(err)
	}
	rec = &promptCapture{inner: &loopModel{finishAfter: 1}}
	env.service.turns.wg.Wait() // 等上一轮的后台记忆压缩收尾，再换模型
	env.service.runner = agent.NewRunner(agent.FixedModel(rec, "loop"), false)
	env.service.limits = agent.Limits{}
	_, events, unsubscribe, err := env.service.StartAndSubscribe(ctx, env.actor, conv.ID, "接着查", AskOptions{Continue: true})
	if err != nil {
		t.Fatal(err)
	}
	for range events { // 等它答完
	}
	unsubscribe()
	waitIdle(t, env.service, conv.ID)
	if !strings.Contains(rec.system(), "接着上一轮的调查") || !strings.Contains(rec.system(), "步数上限") {
		t.Fatalf("接着查时主管应知道上一轮停在哪：%q", rec.system())
	}
	msgs := listMsgs(t, env, conv.ID)
	last := msgs[len(msgs)-1]
	tr, err := env.service.Trace(ctx, env.actor, conv.ID, last.ID)
	if err != nil {
		t.Fatal(err)
	}
	reused := false
	for _, n := range tr.Nodes {
		if n.Kind == agent.TraceNote && strings.Contains(n.Text, "不重查") {
			reused = true
		}
	}
	if !reused {
		t.Fatalf("上次查过的查询应直接用上次的结果：%+v", tr.Nodes)
	}
	// 最近一条已经不是到上限停下的：不能再接着查
	if _, err := env.service.StartTurn(ctx, env.actor, conv.ID, "接着查"); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, env.service, conv.ID)
	if _, _, _, err := env.service.StartAndSubscribe(ctx, env.actor, conv.ID, "接着查", AskOptions{Continue: true}); err == nil {
		t.Fatal("最近一条不是阶段性答复时不能接着查")
	}
}

// 子 Agent 答完就释放；点进之前问题里的子 Agent 直接对它说话：开一轮新的回答、一开始就按上次的进度重启它，
// 提问上记下是对谁说的。设定里关了“允许派子 Agent”时不能这样做。
func TestTellPriorAgentStartsTurn(t *testing.T) {
	env := newTestEnv(t, false)
	env.service.SetTeamSettings(TeamSettings{Enabled: true})
	m := &teamScript{}
	env.service.turns.wg.Wait() // 等上一轮的后台记忆压缩收尾，再换模型
	env.service.runner = agent.NewRunner(agent.FixedModel(m, "script"), false)
	ctx := context.Background()
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	first, err := env.service.Ask(ctx, env.actor, conv.ID, "有哪些机器？", (&eventLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := env.service.Trace(ctx, env.actor, conv.ID, first.ID)
	if err != nil || len(tr.Agents) != 1 || tr.Agents[0].Title != "列机器" {
		t.Fatalf("运行记录里应有子 Agent 的样子：%+v %v", tr, err)
	}
	ref := agent.PriorRef(first.ID, "A1")
	note, started, err := env.service.TellAgent(ctx, env.actor, conv.ID, ref, "再看看 vm-01")
	if err != nil || !started {
		t.Fatalf("没在回答时应开一轮新的回答：%q %v %v", note, started, err)
	}
	waitIdle(t, env.service, conv.ID)
	msgs := listMsgs(t, env, conv.ID)
	question, last := msgs[len(msgs)-2], msgs[len(msgs)-1]
	if question.ToAgent != ref+" 列机器" || question.Content != "再看看 vm-01" {
		t.Fatalf("提问上应记下是对谁说的：%+v", question)
	}
	tr2, err := env.service.Trace(ctx, env.actor, conv.ID, last.ID)
	if err != nil || len(tr2.Agents) != 1 || tr2.Agents[0].RestartOf != ref {
		t.Fatalf("应按上次的进度重启那个子 Agent：%+v %v", tr2, err)
	}
	env.service.SetTeamSettings(TeamSettings{})
	if _, _, err := env.service.TellAgent(ctx, env.actor, conv.ID, ref, "再看看"); !errors.Is(err, ErrTeamOff) {
		t.Fatalf("关了派子 Agent 时不能重启：%v", err)
	}
}

// listMsgs 读会话里的全部消息。
func listMsgs(t *testing.T, env *testEnv, conversationID uint) []Message {
	t.Helper()
	tr, err := env.service.ListMessages(context.Background(), env.actor, conversationID)
	if err != nil {
		t.Fatal(err)
	}
	return tr.Messages
}

// promptCapture 包着一个假模型，记下最近一次的系统提示词。
type promptCapture struct {
	mu    sync.Mutex
	inner model.ToolCallingChatModel
	sys   string
}

func (p *promptCapture) note(input []*schema.Message) {
	if len(input) > 0 && input[0].Role == schema.System {
		p.mu.Lock()
		p.sys = input[0].Content
		p.mu.Unlock()
	}
}

func (p *promptCapture) system() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sys
}

func (p *promptCapture) WithTools(_ []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return p, nil
}

func (p *promptCapture) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	p.note(input)
	return p.inner.Generate(ctx, input, opts...)
}

func (p *promptCapture) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	p.note(input)
	return p.inner.Stream(ctx, input, opts...)
}

// teamScript 是会派子 Agent 的假模型：主管第一步派一个“列机器”的子 Agent（用 list_resources），收到报告写答复；
// 子 Agent 查一次就交报告。
type teamScript struct {
	mu    sync.Mutex
	calls map[string]int
}

var subRole = regexp.MustCompile(`你是 SimpleOps 的子 Agent (A\d+)`)

func (m *teamScript) WithTools(_ []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func (m *teamScript) Generate(_ context.Context, input []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	role := "main"
	if s := subRole.FindStringSubmatch(input[0].Content); s != nil {
		role = s[1]
	}
	m.mu.Lock()
	if m.calls == nil {
		m.calls = map[string]int{}
	}
	m.calls[role]++
	n := m.calls[role]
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
		return schema.AssistantMessage("", []schema.ToolCall{{ID: fmt.Sprintf("%s-%d-%d", role, n, time.Now().UnixNano()),
			Type: "function", Function: schema.FunctionCall{Name: name, Arguments: args}}})
	}
	if role != "main" {
		if !has("list_resources") || !has(`"status"`) {
			return toolCall(tools.NameListResources, `{}`), nil
		}
		return schema.AssistantMessage("机器清单查到了 [E1]。", nil), nil
	}
	switch {
	case has("交了报告"):
		return schema.AssistantMessage("机器见清单 [E1]。", nil), nil
	case has("已经按上次的进度重启"):
		return toolCall(agent.NameWaitAgents, `{"seconds":10}`), nil
	case n == 1 || !has("已派出"):
		return toolCall(agent.NameDispatchAgent, `{"title":"列机器","goal":"列出环境里的机器","tools":["list_resources"]}`), nil
	}
	return toolCall(agent.NameWaitAgents, `{"seconds":10}`), nil
}

func (m *teamScript) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

var _ = event.TypeInterjection

// 反例：别人的会话里不能插话、回答卡片、对子 Agent 说话、看运行记录，一律当作会话不存在（不透露有没有在回答）。
func TestOthersCannotUseCollab(t *testing.T) {
	env := newTestEnv(t, false)
	env.service.SetTeamSettings(TeamSettings{Enabled: true})
	ctx := context.Background()
	other := Actor{UserID: 2, Name: "lisi"}
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	reply, err := env.service.Ask(ctx, env.actor, conv.ID, "有哪些机器？", (&eventLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Interject(ctx, other, conv.ID, "先不查这个"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("别人不能插话：%v", err)
	}
	if _, err := env.service.AnswerCard(ctx, other, conv.ID, "c1", 0, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("别人不能回答卡片：%v", err)
	}
	if _, _, err := env.service.TellAgent(ctx, other, conv.ID, agent.PriorRef(reply.ID, "A1"), "再看看"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("别人不能对子 Agent 说话：%v", err)
	}
	if _, err := env.service.Trace(ctx, other, conv.ID, reply.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("别人不能看运行记录：%v", err)
	}
	// 自己的会话：没在回答时插话是 ErrNoLive；引用写错、续查没有进度都拒绝，不开新的一轮
	if _, err := env.service.Interject(ctx, env.actor, conv.ID, "补充"); !errors.Is(err, ErrNoLive) {
		t.Fatalf("没在回答时插话应是 ErrNoLive：%v", err)
	}
	for _, ref := range []string{"A1", "m0/A1", "m1/../A1", "m1/A1; drop"} {
		if _, started, err := env.service.TellAgent(ctx, env.actor, conv.ID, ref, "再看看"); err == nil || started {
			t.Fatalf("引用 %q 不对应拒绝：started=%v err=%v", ref, started, err)
		}
	}
	if _, _, _, err := env.service.StartAndSubscribe(ctx, env.actor, conv.ID, "接着查", AskOptions{Continue: true}); err == nil {
		t.Fatal("最近一条答复不是到上限停下的，不能接着查")
	}
}

// 共享会话（故障调查）里，回答途中插话、回答卡片、对子 Agent 说话和“停止”一样只有提问人能做：
// 同事能看进度，但不能改掉别人问题的方向。回答途中说的话有字数上限。
func TestLiveActionsOnlyByAsker(t *testing.T) {
	env := newTestEnv(t, false)
	m := env.useBlocking(3)
	ctx := context.Background()
	inc, _ := env.service.CreateIncidentConversation(ctx, env.scope, "故障 #3")
	other := Actor{UserID: 2, Name: "lisi"}
	if _, err := env.service.StartTurn(ctx, env.actor, inc.ID, "db01 为什么慢？"); err != nil {
		t.Fatal(err)
	}
	<-m.started
	if _, err := env.service.Interject(ctx, other, inc.ID, "先不查这个"); !errors.Is(err, ErrLiveForbidden) {
		t.Fatalf("别人不能在我问的回答途中插话，得到 %v", err)
	}
	if _, err := env.service.AnswerCard(ctx, other, inc.ID, "C1", 0, ""); !errors.Is(err, ErrLiveForbidden) {
		t.Fatalf("别人不能回答我问的回答里的卡片，得到 %v", err)
	}
	if _, _, err := env.service.TellAgent(ctx, other, inc.ID, "A1", "别查了"); !errors.Is(err, ErrLiveForbidden) {
		t.Fatalf("别人不能对我问的回答里的子 Agent 说话，得到 %v", err)
	}
	if _, err := env.service.Interject(ctx, env.actor, inc.ID, strings.Repeat("长", maxLiveRunes+1)); !errors.Is(err, ErrTooLong) {
		t.Fatalf("太长的插话应拒绝，得到 %v", err)
	}
	if _, err := env.service.Interject(ctx, env.actor, inc.ID, "只看最近一小时"); err != nil {
		t.Fatalf("提问人自己应能插话：%v", err)
	}
	close(m.release)
	<-m.started
	waitIdle(t, env.service, inc.ID)
	transcript, _ := env.service.ListMessages(ctx, env.actor, inc.ID)
	for _, msg := range transcript.Messages {
		if msg.Interjection && msg.AskedBy != "zhangsan" {
			t.Fatalf("不应存下别人的插话：%+v", msg)
		}
	}
}

// cardScript 是一上来就发询问卡片、然后等回答的主管；发不出卡片时按已有信息答复。
type cardScript struct{}

func (m cardScript) WithTools(_ []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func (m cardScript) Generate(_ context.Context, input []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	last := input[len(input)-1]
	toolCall := func(name, args string) *schema.Message {
		return schema.AssistantMessage("", []schema.ToolCall{{ID: fmt.Sprintf("c-%d", time.Now().UnixNano()),
			Type: "function", Function: schema.FunctionCall{Name: name, Arguments: args}}})
	}
	switch {
	case last.Role == schema.Tool && strings.Contains(last.Content, "不能再发卡片"):
		return schema.AssistantMessage("发不出卡片，按已有信息答复。", nil), nil
	case last.Role == schema.User:
		return toolCall(agent.NameAskUser, `{"question":"查哪台？","options":["db01","web01"],"recommended":0}`), nil
	}
	return toolCall(agent.NameWaitAgents, `{"seconds":600}`), nil
}

func (m cardScript) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

// 等卡片时让出了并发名额，所以同一个人同时停着等卡片的回答有上限：
// 到了上限，新回答里的主管发不出卡片，按已有信息答复，不会一直开新的回答停着占内存。
func TestCardTurnsPerUserCapped(t *testing.T) {
	env := newTestEnv(t, false)
	env.service.SetTeamSettings(TeamSettings{Enabled: true})
	env.service.turns.wg.Wait()
	env.service.runner = agent.NewRunner(agent.FixedModel(cardScript{}, "card"), false)
	ctx := context.Background()
	var waiting []uint
	for i := 0; i < maxCardTurnsPerUser; i++ {
		conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
		if _, err := env.service.StartTurn(ctx, env.actor, conv.ID, "帮我查一下"); err != nil {
			t.Fatal(err)
		}
		waiting = append(waiting, conv.ID)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if mine, _ := env.service.turns.cardWaiting(&[]uint{env.actor.UserID}[0]); mine == maxCardTurnsPerUser {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("前几个回答应停着等卡片")
		}
		time.Sleep(20 * time.Millisecond)
	}
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	if _, err := env.service.StartTurn(ctx, env.actor, conv.ID, "再帮我查一下"); err != nil {
		t.Fatal(err)
	}
	waiting = append(waiting, conv.ID) // 没拦住时它也停着等卡片，最后一起停掉
	for {
		if state, _ := env.service.turns.state(ctx, conv.ID); state == nil {
			break
		}
		if mine, _ := env.service.turns.cardWaiting(&[]uint{env.actor.UserID}[0]); mine > maxCardTurnsPerUser {
			for _, id := range waiting {
				_ = env.service.Stop(ctx, env.actor, id)
			}
			t.Fatalf("到了上限还能发卡片：%d 个回答在等卡片", mine)
		}
		if time.Now().After(deadline.Add(10 * time.Second)) {
			t.Fatal("第 4 个回答没有结束")
		}
		time.Sleep(20 * time.Millisecond)
	}
	waiting = waiting[:len(waiting)-1]
	msgs := listMsgs(t, env, conv.ID)
	if last := msgs[len(msgs)-1]; !strings.Contains(last.Content, "发不出卡片") {
		t.Fatalf("到了上限，新回答应发不出卡片、按已有信息答复：%q", last.Content)
	}
	for _, id := range waiting {
		if err := env.service.Stop(ctx, env.actor, id); err != nil {
			t.Fatal(err)
		}
		waitIdle(t, env.service, id)
	}
}
