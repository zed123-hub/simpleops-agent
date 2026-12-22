package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// 追问时，沿用的资料先占了 E1，这一轮查到的从 E2 编起；答完来源从 E1 重新编号（evidence/renumber.go）。
// 答完还看得到的别处——协作面板里的报告和消息、小字提示、询问卡片、置顶存的那份——编号要和来源一样。

// stepScript 是照着写好的步骤走的假模型：主管（main）、每个子 Agent（A1……）各一串，走完了重复最后一步。
type stepScript struct {
	mu    sync.Mutex
	seq   int
	steps map[string][]schema.Message
	first map[string]string // 每个子 Agent 这一轮收到的第一条消息
}

// play 换上这一轮的步骤。
func (m *stepScript) play(steps map[string][]schema.Message) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.steps, m.first = steps, map[string]string{}
}

func (m *stepScript) WithTools(_ []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func (m *stepScript) Generate(_ context.Context, input []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	role := "main"
	if s := subRole.FindStringSubmatch(input[0].Content); s != nil {
		role = s[1]
		if m.first[role] == "" {
			m.first[role] = input[1].Content
		}
	}
	steps := m.steps[role]
	if len(steps) > 1 {
		m.steps[role] = steps[1:]
	}
	msg := steps[0]
	msg.ToolCalls = slices.Clone(msg.ToolCalls)
	for i := range msg.ToolCalls {
		m.seq++
		msg.ToolCalls[i].ID = fmt.Sprint("call-", m.seq)
	}
	return &msg, nil
}

func (m *stepScript) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	return schema.StreamReaderFromArray([]*schema.Message{msg}), err
}

func use(name, args string) schema.Message {
	return *schema.AssistantMessage("", []schema.ToolCall{{Type: "function", Function: schema.FunctionCall{Name: name, Arguments: args}}})
}

func write(text string) schema.Message { return *schema.AssistantMessage(text, nil) }

// anyCitation 匹配任何写着证据编号的地方。
var anyCitation = regexp.MustCompile(`\[E[\d,]+\]`)

func TestFollowUpCitationsMatchSources(t *testing.T) {
	env := newTestEnv(t, false)
	env.service.SetTeamSettings(TeamSettings{Enabled: true})
	m := &stepScript{}
	env.service.runner = agent.NewRunner(agent.FixedModel(m, "script"), false)
	ctx := context.Background()
	conv := newChat(t, env)
	const cpu = `{"promql":"up","start":"now-1h"}`
	wait := use(agent.NameWaitAgents, `{"seconds":10}`)

	// ask 提问并等它答完，返回答复、运行记录和页面收到的事件；有询问卡片就选第二个。
	ask := func(question string) (Message, *RunTrace, []event.Event) {
		t.Helper()
		got, stream, unsubscribe, err := env.service.StartAndSubscribe(ctx, env.actor, conv, question, AskOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer unsubscribe()
		for e := range stream {
			got = append(got, e)
			if a, ok := e.Data.(event.Activity); ok && a.Type == "card" && a.Status == "等你回答" {
				if _, err := env.service.AnswerCard(ctx, env.actor, conv, a.Ref.ID, 1, ""); err != nil {
					t.Fatal(err)
				}
			}
		}
		waitIdle(t, env.service, conv)
		var reply Message // 假模型答得快，回答卡片的那句话可能存在答复后面
		for _, msg := range listMsgs(t, env, conv) {
			if msg.Role == RoleAssistant {
				reply = msg
			}
		}
		tr, err := env.service.Trace(ctx, env.actor, conv, reply.ID)
		if err != nil {
			t.Fatal(err)
		}
		return reply, tr, got
	}

	// 第一问：主管自己查，答复引用 E1
	m.play(map[string][]schema.Message{"main": {use(tools.NameListResources, `{}`), write("机器见清单 [E1]。")}})
	if first, _, _ := ask("有哪些机器？"); first.Content != "机器见清单 [E1]。" {
		t.Fatalf("第一问的答复不对：%q", first.Content)
	}

	// 第二问：E1 是上一问带过来的，答复没引用；子 Agent 查到 E2、E3，答复里是 E1、E2
	m.play(map[string][]schema.Message{
		"main": {
			use(agent.NameDispatchAgent, `{"title":"看机器","goal":"对照上次的清单 [E1] 看有没有变化"}`), wait,
			use(agent.NameAskUser, `{"question":"CPU 有点高 [E3]，先看哪个？","options":["机器","CPU"],"recommended":0}`), wait,
			write("机器没变 [E2]，CPU 最高 42.5% [E3]。"),
		},
		"A1": {
			use(tools.NameListResources, `{}`), use(tools.NameQueryPrometheus, cpu),
			use(agent.NameSendMessage, `{"to":"main","text":"还是那几台 [E2]"}`),
			write("机器和 CPU 都看了 [E2,E3]，清单和上次 [E1] 一样，另见 [E9]。"),
		},
	})
	second, trace, events := ask("分头再看一次")
	if second.Content != "机器没变 [E1]，CPU 最高 42.5% [E2]。" || len(second.Sources.Items) != 2 {
		t.Fatalf("答复的来源应从 E1 编起：%q %+v", second.Content, second.Sources)
	}
	const report = "机器和 CPU 都看了 [E1][E2]，清单和上次 一样，另见 。"
	a1 := trace.Agents[0]
	if a1.Report != report || !strings.Contains(a1.Brief, "对照上次的清单 看有没有变化") {
		t.Fatalf("报告里的编号应和来源一样；上次的清单答复没引用、来源里没有，编号去掉；编出来的 E9 本来就会删掉：%+v", a1)
	}
	var registered []string
	for _, n := range trace.Nodes {
		if n.Agent != "A1" {
			continue
		}
		registered = append(registered, n.Evidence...)
		if n.Kind == agent.TraceMessage && n.Text != "还是那几台 [E1]" || n.Kind == agent.TraceAgent && n.Report != report ||
			n.Tool == agent.NameSendMessage && n.Arguments != `{"to":"main","text":"还是那几台 [E1]"}` {
			t.Fatalf("发给主管的消息、面板上的报告也要换：%+v", n)
		}
	}
	if !reflect.DeepEqual(registered, []string{"E1", "E2"}) {
		t.Fatalf("子 Agent 查到的就是来源里的 E1、E2：%v", registered)
	}
	// 小字提示、询问卡片：存下来的换了，正开着的页面在答完之前也收到了换过的
	lines := func(list []event.Activity) string {
		text := map[string]string{} // 同一行只看最新的
		for _, a := range list {
			var card struct{ Question string }
			_ = json.Unmarshal(a.Data, &card)
			text[a.ID] = a.Title + "|" + card.Question
		}
		return fmt.Sprint(text)
	}
	saved := lines(second.Activities)
	if !strings.Contains(saved, "还是那几台 [E1]") || !strings.Contains(saved, "CPU 有点高 [E2]，先看哪个？|CPU 有点高 [E2]，先看哪个？") {
		t.Fatalf("小字提示、询问卡片里的编号应和来源一样：%s", saved)
	}
	var pushed []event.Activity
	for _, e := range events {
		if a, ok := e.Data.(event.Activity); ok {
			pushed = append(pushed, a)
		}
	}
	if live := lines(pushed); live != saved || events[len(events)-1].Type != event.TypeDone {
		t.Fatalf("开着的页面看到的应和存下来的一样：\n%s\n%s", live, saved)
	}
	// 回答卡片存成的那句话留在对话里，之后的问题也看得到：引的问题不带编号
	for _, msg := range listMsgs(t, env, conv) {
		if msg.Interjection && msg.Content != "（回答「CPU 有点高，先看哪个？」）CPU" {
			t.Fatalf("引的问题里不该带这一轮的编号：%q", msg.Content)
		}
	}

	// 置顶以后第三问让它接着干：存的那份和面板上一样；它看到的旧编号都写成“上次的”，新报告只有这一轮的编号
	ref := agent.PriorRef(second.ID, "A1")
	r, err := env.service.PinAgent(ctx, env.actor, conv, ref, true)
	if err != nil || r.Agents[0].Report != report || r.Agents[0].Brief != a1.Brief {
		t.Fatalf("置顶存的应和运行记录里的一样：%+v %v", r, err)
	}
	m.play(map[string][]schema.Message{
		"main": {use(agent.NameRestartAgent, `{"agent":"`+ref+`","instruction":"只再看一次 CPU"}`), wait, write("CPU 没变 [E4]。")},
		"A1":   {use(tools.NameQueryPrometheus, cpu), write("CPU 和上次差不多 [E4]。")},
	})
	third, trace, _ := ask("CPU 现在呢？")
	brief := m.first["A1"]
	if !strings.Contains(brief, "> 机器和 CPU 都看了 （上次的 E1）（上次的 E2）") || anyCitation.MatchString(brief) {
		t.Fatalf("重启时旧编号应写成“上次的”，不能当成这一轮的证据：\n%s", brief)
	}
	if third.Content != "CPU 没变 [E1]。" || len(third.Sources.Items) != 1 || trace.Agents[0].Report != "CPU 和上次差不多 [E1]。" {
		t.Fatalf("第三问的答复、来源、报告应都是 E1：%q %+v %+v", third.Content, third.Sources, trace.Agents)
	}
	if got := rosterOf(t, env, conv).Agents[0]; !got.Pinned || got.MessageID != third.ID || got.Report != "CPU 和上次差不多 [E1]。" {
		t.Fatalf("置顶换成这次的，编号也是换过的：%+v", got)
	}
}

// 同一条答复存两次：编号只换一次，存下来的不变；续查用的进度留着原来的编号，和它带的证据对得上。
func TestSaveTraceTwice(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	conv, err := env.service.getConversation(ctx, newChat(t, env))
	if err != nil {
		t.Fatal(err)
	}
	items := []evidence.Evidence{{ID: "E1", Reused: true}, {ID: "E2"}, {ID: "E3"}}
	_, renumbered := evidence.Renumber(items, "[E2][E3]")
	recite := func(text string) string { return evidence.RewriteNotes(text, items, renumbered) }
	reply := &Message{ConversationID: conv.ID, Role: RoleAssistant, Content: "答复 [E1][E2]"}
	if err := env.service.db.Create(reply).Error; err != nil {
		t.Fatal(err)
	}
	trace := agent.NewTrace(nil)
	trace.Add(agent.TraceNode{Kind: agent.TraceAgent, Agent: "A1", Role: agent.RoleSubAgent, Report: "报告 [E2][E3]", Evidence: []string{"E2", "E3"}})
	result := &agent.TurnResult{
		Agents:     []agent.AgentSnapshot{{ID: "A1", Status: "done", Report: "报告 [E2][E3]"}},
		Checkpoint: &agent.Checkpoint{Draft: "写到 [E3]", Reports: []agent.CheckpointReport{{Report: "报告 [E2][E3]"}}},
	}
	stored := func() string {
		var row RunTrace
		if err := env.service.db.Take(&row, "message_id = ?", reply.ID).Error; err != nil {
			t.Fatal(err)
		}
		if n := row.Nodes[0]; n.Report != "报告 [E1][E2]" || !reflect.DeepEqual(n.Evidence, []string{"E1", "E2"}) || row.Agents[0].Report != n.Report {
			t.Fatalf("存的编号应和答复一样：%+v", row)
		}
		if cp := row.Checkpoint; cp.Draft != "写到 [E3]" || cp.Reports[0].Report != "报告 [E2][E3]" || cp.Evidence[2].ID != "E3" {
			t.Fatalf("进度里的编号不能换：%+v", cp)
		}
		data, _ := json.Marshal(row)
		return string(data)
	}
	first := env.service.saveTrace(ctx, conv, reply, trace, result, items, renumbered, recite)
	saved := stored()
	time.Sleep(10 * time.Millisecond)
	second := env.service.saveTrace(ctx, conv, reply, trace, result, items, renumbered, recite)
	if again := stored(); again != saved || !reflect.DeepEqual(first.Agents, second.Agents) || !reflect.DeepEqual(first.Nodes, second.Nodes) {
		t.Fatalf("再存一次不该变：\n%s\n%s\n%+v\n%+v", saved, again, first, second)
	}
	if result.Agents[0].Report != "报告 [E2][E3]" {
		t.Fatalf("手上的结果不能动：%+v", result.Agents[0])
	}
}
