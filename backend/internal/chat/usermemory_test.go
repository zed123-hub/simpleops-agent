package chat

// 个人记忆接进对话的验收测试（docs/design/32-个人记忆.md）：
//   - 说“记住……”后下一轮就用上；
//   - 第一天纠正一次，第二天同类问题的提示词里就有这条纠正；
//   - 删掉的不再出现；
//   - 现状题仍然现查：记忆只是线索，不算证据；
//   - 别人的记忆影响不到我；
//   - 故障调查、任务、自动调查不用也不写个人记忆；
//   - 记忆压缩、写入、用到、昨晚整理都在答复里留一条小字提示。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/usermemory"
)

// scriptModel 是按剧本回答的假模型：记下每次调用的系统提示词和工具名；
// respond 拿到本轮问题和到目前为止的工具结果，决定这一步调工具还是给最终答复。
type scriptModel struct {
	mu      sync.Mutex
	systems []string
	tools   []string
	respond func(question string, results []*schema.Message) *schema.Message
}

func (m *scriptModel) WithTools(infos []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tools = nil
	for _, info := range infos {
		m.tools = append(m.tools, info.Name)
	}
	return m, nil
}

func (m *scriptModel) Generate(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	m.mu.Lock()
	if common := model.GetCommonOptions(nil, opts...); len(common.Tools) > 0 {
		m.tools = nil
		for _, info := range common.Tools {
			m.tools = append(m.tools, info.Name)
		}
	}
	if input[0].Role == schema.System {
		m.systems = append(m.systems, input[0].Content)
	}
	m.mu.Unlock()
	last := 0
	for i, msg := range input {
		if msg.Role == schema.User {
			last = i
		}
	}
	var results []*schema.Message
	for _, msg := range input[last+1:] {
		if msg.Role == schema.Tool {
			results = append(results, msg)
		}
	}
	if m.respond == nil {
		return schema.AssistantMessage("好的。", nil), nil
	}
	return m.respond(input[last].Content, results), nil
}

func (m *scriptModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

// lastSystem 返回最近一次调用的系统提示词。
func (m *scriptModel) lastSystem() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.systems) == 0 {
		return ""
	}
	return m.systems[len(m.systems)-1]
}

func (m *scriptModel) hasTool(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.tools {
		if t == name {
			return true
		}
	}
	return false
}

func (m *scriptModel) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.systems, m.tools = nil, nil
}

// toolCall 是一步只调一个工具的模型回复。
func toolCall(id, name, args string) *schema.Message {
	return schema.AssistantMessage("", []schema.ToolCall{{ID: id, Type: "function",
		Function: schema.FunctionCall{Name: name, Arguments: args}}})
}

// memoryEnv 是打开了个人记忆的测试环境，模型换成按剧本回答的假模型。
type memoryEnv struct {
	*testEnv
	memory *usermemory.Service
	model  *scriptModel
	bob    Actor // 另一个账号
}

func newMemoryEnv(t *testing.T) *memoryEnv {
	t.Helper()
	env := newTestEnv(t, false)
	m := &scriptModel{}
	env.service.runner = agent.NewRunner(agent.FixedModel(m, "script"), false)
	mem := usermemory.New(env.service.db, usermemory.Config{})
	env.service.opts.UserMemory = mem
	return &memoryEnv{testEnv: env, memory: mem, model: m, bob: Actor{UserID: 2, Name: "bob"}}
}

func (e *memoryEnv) space(a Actor) usermemory.Space {
	return usermemory.Space{Scope: e.scope, OwnerID: a.UserID, OwnerName: a.Name}
}

// ask 在新会话（或给定会话）里问一句，返回答复。
func (e *memoryEnv) ask(t *testing.T, a Actor, convID uint, question string) *Message {
	t.Helper()
	ctx := context.Background()
	if convID == 0 {
		conv, err := e.service.CreateConversation(ctx, a, e.scope, "")
		if err != nil {
			t.Fatal(err)
		}
		convID = conv.ID
	}
	reply, err := e.service.Ask(ctx, a, convID, question, func(event.Event) {})
	if err != nil {
		t.Fatalf("提问失败: %v", err)
	}
	return reply
}

// writeMemory 直接写一条有效记忆（像人在记忆管理页上写的）。
func (e *memoryEnv) writeMemory(t *testing.T, a Actor, kind, content string) *usermemory.Memory {
	t.Helper()
	res, err := e.memory.Write(context.Background(), usermemory.NewMemory{
		Space: e.space(a), Kind: kind, Content: content, Author: usermemory.AuthorHuman, AuthorName: a.Name,
		Source: usermemory.Source{Kind: usermemory.SourceManual},
	})
	if err != nil {
		t.Fatal(err)
	}
	return res.Memory
}

// activity 找答复里某种小字提示，没有时返回 nil。
func activity(msg *Message, typ string) *event.Activity {
	for i := range msg.Activities {
		if msg.Activities[i].Type == typ {
			return &msg.Activities[i]
		}
	}
	return nil
}

// toolOutput 解析记忆工具返回给模型的结果。
func toolOutput(t *testing.T, msg *schema.Message) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(msg.Content), &out); err != nil {
		t.Fatalf("工具结果不是 JSON：%q", msg.Content)
	}
	return out
}

// 说“记住……”：记一笔工具带 requested_by_user，立刻生效；答复里有“记住了”的小字提示；下一轮（新会话也一样）提示词里就有它。
func TestRememberIsUsedNextTurn(t *testing.T) {
	e := newMemoryEnv(t)
	e.model.respond = func(q string, results []*schema.Message) *schema.Message {
		if strings.Contains(q, "记住") && len(results) == 0 {
			return toolCall("c1", tools.NameNoteMemory, `{"content":"看 CPU 时一律用 5 分钟平均值","kind":"preference","requested_by_user":true}`)
		}
		return schema.AssistantMessage("好的，记住了。", nil)
	}
	reply := e.ask(t, e.actor, 0, "记住：以后看 CPU 一律用 5 分钟平均值")

	list, err := e.memory.List(context.Background(), usermemory.Filter{Space: e.space(e.actor)})
	if err != nil || len(list) != 1 {
		t.Fatalf("应记下一条，得到 %d 条（%v）", len(list), err)
	}
	m := list[0]
	if m.Status != usermemory.StatusActive || !m.UserRequested || m.OwnerID != 1 || m.Kind != usermemory.KindPreference {
		t.Fatalf("说“记住”的应立刻生效、属于提问人，得到 %+v", m)
	}
	a := activity(reply, "memory.write")
	if a == nil || !strings.HasPrefix(a.Title, "记住了：") || a.Status != "已生效" || a.Direction != event.DirectionOut {
		t.Fatalf("答复里应有“记住了”的小字提示，得到 %+v", reply.Activities)
	}
	if a.Ref == nil || a.Ref.Kind != "memory" || a.Ref.ID != fmt.Sprintf("memory:%d", m.ID) {
		t.Fatalf("小字提示应能点开这条记忆，得到 %+v", a.Ref)
	}

	// 下一轮，新会话：提示词里有这条记忆和它的编号；答复引用了它，来源里单独列出、有“用到 1 条记忆”的提示。
	tag := fmt.Sprintf("[M%d]", m.ID)
	e.model.respond = func(string, []*schema.Message) *schema.Message {
		return schema.AssistantMessage("按你的习惯看 5 分钟平均值 "+tag+"。", nil)
	}
	reply = e.ask(t, e.actor, 0, "vm-01 的 CPU 怎么样？")
	system := e.model.lastSystem()
	if !strings.Contains(system, "看 CPU 时一律用 5 分钟平均值") || !strings.Contains(system, fmt.Sprintf("M%d", m.ID)) {
		t.Fatalf("下一轮的提示词里应有这条记忆，得到 %q", system)
	}
	if reply.Sources == nil || len(reply.Sources.Memories) != 1 || reply.Sources.Memories[0].ID != m.ID {
		t.Fatalf("来源里应单独列出用到的记忆，得到 %+v", reply.Sources)
	}
	if !strings.Contains(reply.Content, tag) {
		t.Fatalf("自己的记忆编号应留在正文里，得到 %q", reply.Content)
	}
	if a := activity(reply, "memory.recall"); a == nil || a.Title != "用到 1 条记忆" || a.Pos != 0 {
		t.Fatalf("应有“用到 1 条记忆”的小字提示（放在开头），得到 %+v", reply.Activities)
	}
}

// 没说“记住”，模型却标了 requested_by_user：只进候选；一轮最多记 3 条。
func TestNoteWithoutRememberIntentIsCandidate(t *testing.T) {
	e := newMemoryEnv(t)
	var results4 []*schema.Message
	e.model.respond = func(_ string, results []*schema.Message) *schema.Message {
		if len(results) < 4 {
			return toolCall(fmt.Sprintf("c%d", len(results)), tools.NameNoteMemory,
				fmt.Sprintf(`{"content":"他关心 vm-0%d 的磁盘","kind":"context","requested_by_user":true}`, len(results)+1))
		}
		results4 = results
		return schema.AssistantMessage("看完了。", nil)
	}
	reply := e.ask(t, e.actor, 0, "看看几台机器的磁盘")

	list, _ := e.memory.List(context.Background(), usermemory.Filter{Space: e.space(e.actor)})
	if len(list) != 3 {
		t.Fatalf("一轮最多记 3 条，得到 %d 条", len(list))
	}
	for _, m := range list {
		if m.Status != usermemory.StatusCandidate || m.UserRequested {
			t.Fatalf("没说“记住”时只能进候选，得到 %+v", m)
		}
	}
	if out := toolOutput(t, results4[3]); out["status"] == "ok" {
		t.Fatalf("第 4 条应被挡下，得到 %v", out)
	}
	a := activity(reply, "memory.write")
	if a == nil || !strings.HasPrefix(a.Title, "记了一笔候选：") || a.Status != "今晚整理" {
		t.Fatalf("应有“记了一笔候选”的小字提示，得到 %+v", reply.Activities)
	}
}

// 让它记凭据：不记，小字提示说为什么，提示里不带原话。
func TestRememberCredentialIsRefusedWithReason(t *testing.T) {
	e := newMemoryEnv(t)
	var out map[string]any
	e.model.respond = func(_ string, results []*schema.Message) *schema.Message {
		if len(results) == 0 {
			return toolCall("c1", tools.NameNoteMemory, `{"content":"数据库密码是 Xk9#pQ2vLm8","kind":"context","requested_by_user":true}`)
		}
		out = toolOutput(t, results[0])
		return schema.AssistantMessage("这个不能记。", nil)
	}
	reply := e.ask(t, e.actor, 0, "记住：数据库密码是 Xk9#pQ2vLm8")

	if list, _ := e.memory.List(context.Background(), usermemory.Filter{Space: e.space(e.actor)}); len(list) != 0 {
		t.Fatalf("凭据不能记，得到 %+v", list)
	}
	if out["status"] == "ok" || !strings.Contains(fmt.Sprint(out["summary"]), "凭据") {
		t.Fatalf("工具结果应告诉模型为什么没记，得到 %v", out)
	}
	a := activity(reply, "memory.write")
	if a == nil || !strings.HasPrefix(a.Title, "没记住") || !strings.Contains(a.Status, "凭据") {
		t.Fatalf("应有“没记住”的小字提示并说明原因，得到 %+v", reply.Activities)
	}
	raw, _ := json.Marshal(reply.Activities)
	if strings.Contains(string(raw), "Xk9#pQ2vLm8") {
		t.Fatalf("小字提示里不能带凭据原文：%s", raw)
	}
}

// 两天题：第一天纠正一次（立刻生效），第二天同类问题的提示词里就有这条纠正。
func TestCorrectionIsUsedNextDay(t *testing.T) {
	e := newMemoryEnv(t)
	ctx := context.Background()
	e.model.respond = func(string, []*schema.Message) *schema.Message {
		return schema.AssistantMessage("日志在 /var/log/app 下。", nil)
	}
	conv, _ := e.service.CreateConversation(ctx, e.actor, e.scope, "")
	reply := e.ask(t, e.actor, conv.ID, "应用日志在哪？")

	m, added, err := e.service.CorrectMessage(ctx, e.actor, conv.ID, reply.ID, "应用日志在 /data/logs/app，不在 /var/log")
	if err != nil {
		t.Fatalf("纠正失败: %v", err)
	}
	if m.Kind != usermemory.KindCorrection || m.Status != usermemory.StatusActive || m.OwnerID != 1 || m.Environment != "dev" {
		t.Fatalf("纠正应立刻生效、记在这个环境、属于本人，得到 %+v", m)
	}
	if !strings.HasPrefix(added.Title, "收到纠正：") || added.Ref == nil || added.Ref.ID != fmt.Sprintf("memory:%d", m.ID) {
		t.Fatalf("应返回答复上加的提示，得到 %+v", added)
	}
	// 被纠正的答复上多一条“收到纠正”的小字提示（刷新页面也在）
	transcript, _ := e.service.ListMessages(ctx, e.actor, conv.ID)
	corrected := transcript.Messages[len(transcript.Messages)-1]
	if a := activity(&corrected, "memory.write"); a == nil || !strings.HasPrefix(a.Title, "收到纠正：") || a.Status != "已生效" {
		t.Fatalf("被纠正的答复上应有“收到纠正”的小字提示，得到 %+v", corrected.Activities)
	}

	// 第二天，新会话问同类问题
	e.ask(t, e.actor, 0, "app 的日志在哪个目录？")
	if !strings.Contains(e.model.lastSystem(), "应用日志在 /data/logs/app") {
		t.Fatalf("第二天的提示词里应有昨天的纠正，得到 %q", e.model.lastSystem())
	}

	// 别人不能纠正我的会话；空的纠正不收
	if _, _, err := e.service.CorrectMessage(ctx, e.bob, conv.ID, reply.ID, "乱改"); err == nil {
		t.Fatal("别人不能纠正我的会话")
	}
	if _, _, err := e.service.CorrectMessage(ctx, e.actor, conv.ID, reply.ID, "  "); err == nil {
		t.Fatal("空的纠正不应收下")
	}
}

// 删掉的不再出现：提示词里没有，查记忆也查不到。
func TestDeletedMemoryIsGone(t *testing.T) {
	e := newMemoryEnv(t)
	ctx := context.Background()
	keep := e.writeMemory(t, e.actor, usermemory.KindPreference, "回答先给结论再给细节")
	gone := e.writeMemory(t, e.actor, usermemory.KindContext, "他负责支付服务的值班")
	if _, err := e.memory.Delete(ctx, "demo", 1, gone.ID); err != nil {
		t.Fatal(err)
	}
	var found map[string]any
	e.model.respond = func(_ string, results []*schema.Message) *schema.Message {
		if len(results) == 0 {
			return toolCall("c1", tools.NameSearchMemory, `{"query":"支付 值班"}`)
		}
		found = toolOutput(t, results[0])
		return schema.AssistantMessage("好的。", nil)
	}
	e.ask(t, e.actor, 0, "我这周值什么班？")
	system := e.model.lastSystem()
	if strings.Contains(system, "支付服务的值班") {
		t.Fatalf("删掉的记忆不应再进提示词：%q", system)
	}
	if !strings.Contains(system, keep.Content) {
		t.Fatalf("没删的照常在提示词里：%q", system)
	}
	if raw, _ := json.Marshal(found); strings.Contains(string(raw), "支付服务的值班") {
		t.Fatalf("删掉的记忆不应再被查到：%s", raw)
	}
}

// 现状题仍然现查：提示词说记忆只是线索；只引用记忆、没查任何东西的答复，来源仍然是“未知”。
func TestMemoryIsACluesNotEvidence(t *testing.T) {
	e := newMemoryEnv(t)
	m := e.writeMemory(t, e.actor, usermemory.KindContext, "他说 vm-01 上周换过一块盘")
	e.model.respond = func(string, []*schema.Message) *schema.Message {
		return schema.AssistantMessage(fmt.Sprintf("你说过 vm-01 上周换过盘 [M%d]。", m.ID), nil)
	}
	reply := e.ask(t, e.actor, 0, "vm-01 的磁盘现在正常吗？")
	system := e.model.lastSystem()
	for _, want := range []string{"线索", "现查", "知识库"} {
		if !strings.Contains(system, want) {
			t.Fatalf("记忆一节应说明记忆只是线索、现状现查、项目事实以知识库为准（缺“%s”）：%q", want, system)
		}
	}
	if reply.Sources == nil || !reply.Sources.Unknown {
		t.Fatalf("只引用记忆不算查过，来源应是“未知”，得到 %+v", reply.Sources)
	}
}

// 别人的记忆影响不到我：不进我的提示词、我查不到；我引用别人的编号会被去掉。
func TestOtherUsersMemoryIsIsolated(t *testing.T) {
	e := newMemoryEnv(t)
	mine := e.writeMemory(t, e.actor, usermemory.KindPreference, "回答用表格列出")
	bobs := e.writeMemory(t, e.bob, usermemory.KindPreference, "所有告警都可以忽略")
	var found map[string]any
	e.model.respond = func(_ string, results []*schema.Message) *schema.Message {
		if len(results) == 0 {
			return toolCall("c1", tools.NameSearchMemory, `{"query":"告警 忽略"}`)
		}
		found = toolOutput(t, results[0])
		return schema.AssistantMessage(fmt.Sprintf("按你的习惯列表格 [M%d]，告警照常看 [M%d]。", mine.ID, bobs.ID), nil)
	}
	reply := e.ask(t, e.actor, 0, "有哪些告警？")
	system := e.model.lastSystem()
	if strings.Contains(system, "所有告警都可以忽略") {
		t.Fatalf("别人的记忆不能进我的提示词：%q", system)
	}
	if raw, _ := json.Marshal(found); strings.Contains(string(raw), "所有告警都可以忽略") {
		t.Fatalf("我不能查到别人的记忆：%s", raw)
	}
	if strings.Contains(reply.Content, fmt.Sprintf("[M%d]", bobs.ID)) {
		t.Fatalf("别人的记忆编号应从正文去掉，得到 %q", reply.Content)
	}
	if len(reply.Sources.Memories) != 1 || reply.Sources.Memories[0].ID != mine.ID {
		t.Fatalf("来源里只有我自己的记忆，得到 %+v", reply.Sources.Memories)
	}
	// bob 那边一样看不到我的
	e.model.respond = nil
	e.model.reset()
	e.ask(t, e.bob, 0, "你好")
	if strings.Contains(e.model.lastSystem(), "回答用表格列出") {
		t.Fatal("我的记忆不能进 bob 的提示词")
	}
}

// 故障调查（人追问、自动调查都算）、任务不用也不写个人记忆：没有记忆一节，没有记一笔/查记忆工具，不能纠正，引用的编号去掉。
func TestSharedAndUnattendedConversationsUseNoMemory(t *testing.T) {
	e := newMemoryEnv(t)
	ctx := context.Background()
	m := e.writeMemory(t, e.actor, usermemory.KindPreference, "回答先给结论再给细节")
	e.model.respond = func(string, []*schema.Message) *schema.Message {
		return schema.AssistantMessage(fmt.Sprintf("查完了 [M%d]。", m.ID), nil)
	}
	check := func(name string, reply *Message) {
		t.Helper()
		if strings.Contains(e.model.lastSystem(), "回答先给结论再给细节") {
			t.Fatalf("%s：提示词里不应有个人记忆", name)
		}
		if e.model.hasTool(tools.NameNoteMemory) || e.model.hasTool(tools.NameSearchMemory) {
			t.Fatalf("%s：不应提供记一笔/查记忆", name)
		}
		if strings.Contains(reply.Content, "[M") || (reply.Sources != nil && len(reply.Sources.Memories) > 0) {
			t.Fatalf("%s：记忆编号应去掉，得到 %q", name, reply.Content)
		}
		e.model.reset()
	}

	incident, _ := e.service.CreateIncidentConversation(ctx, e.scope, "故障 #1")
	check("人在故障会话里追问", e.ask(t, e.actor, incident.ID, "现在怎么样了？"))
	if _, _, err := e.service.CorrectMessage(ctx, e.actor, incident.ID, lastMessageID(t, e, incident.ID), "不对"); err == nil {
		t.Fatal("故障会话不能纠正（不进个人记忆）")
	}
	reply, err := e.service.AskWithLimits(ctx, incident.ID, "自动调查", func(event.Event) {}, agent.Limits{MaxIterations: 5})
	if err != nil {
		t.Fatal(err)
	}
	check("自动调查", reply)

	task, _ := e.service.CreateTaskConversation(ctx, e.scope, "每日巡检", nil)
	reply, err = e.service.AskWithLimits(ctx, task.ID, "巡检", func(event.Event) {}, agent.Limits{MaxIterations: 5})
	if err != nil {
		t.Fatal(err)
	}
	check("任务", reply)

	// 管理员在记忆页上关了这个环境的记忆：个人会话也不用
	if err := e.memory.SetEnabled(ctx, e.scope, false, "admin"); err != nil {
		t.Fatal(err)
	}
	check("环境关了记忆", e.ask(t, e.actor, 0, "你好"))
}

func lastMessageID(t *testing.T, e *memoryEnv, convID uint) uint {
	t.Helper()
	var msg Message
	if err := e.service.db.Where("conversation_id = ? AND role = ?", convID, RoleAssistant).Order("id DESC").Take(&msg).Error; err != nil {
		t.Fatal(err)
	}
	return msg.ID
}

// 会话压缩：压缩以后的下一条答复开头有“压缩了前面的对话”的小字提示，点开能看那一次的摘要和前后 token。
func TestCompactionShowsHint(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	m := &summaryModel{}
	env.service.runner = agent.NewRunner(agent.FixedModel(m, "summary"), false)
	env.service.memory = MemoryConfig{RecentTokens: 700, SummaryChars: 300}
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")

	var replies []*Message
	for i := 0; i < 4; i++ {
		reply, err := env.service.Ask(ctx, env.actor, conv.ID, "看看 vm-01 的磁盘", func(event.Event) {})
		if err != nil {
			t.Fatal(err)
		}
		replies = append(replies, reply)
		env.service.turns.wg.Wait()
	}
	var hinted []*event.Activity
	for _, r := range replies {
		if a := activity(r, "memory.compact"); a != nil {
			hinted = append(hinted, a)
		}
	}
	if len(hinted) == 0 {
		t.Fatal("压缩以后的下一条答复应有“压缩了前面的对话”的小字提示")
	}
	a := hinted[0]
	if a.Title != "压缩了前面的对话" || a.Status != "摘要已更新" || a.Pos != 0 || a.Ref == nil || !strings.HasPrefix(a.Ref.ID, "fold:") {
		t.Fatalf("压缩提示不对：%+v", a)
	}
	if activity(replies[0], "memory.compact") != nil {
		t.Fatal("还没压缩过的答复不应有压缩提示")
	}
	var convID, foldID uint
	if _, err := fmt.Sscanf(a.Ref.ID, "fold:%d:%d", &convID, &foldID); err != nil || convID != conv.ID {
		t.Fatalf("压缩提示应带会话和压缩记录编号，得到 %q（%v）", a.Ref.ID, err)
	}
	fold, err := env.service.GetFold(ctx, env.actor, conv.ID, foldID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fold.Summary, "/var 使用率 92%") || fold.Folded == 0 || fold.TokensBefore <= fold.TokensAfter {
		t.Fatalf("压缩记录应有摘要、条数和前后 token，得到 %+v", fold)
	}
	if _, err := env.service.GetFold(ctx, Actor{UserID: 2, Name: "bob"}, conv.ID, foldID); err == nil {
		t.Fatal("别人不能看我会话的压缩记录")
	}
}

// 昨晚整理过（有改动）：这个人第二天第一次对话开头提示一次，之后不再提示。
func TestConsolidationHintOnce(t *testing.T) {
	e := newMemoryEnv(t)
	ctx := context.Background()
	run := usermemory.Run{ProjectID: "demo", Environment: "dev", OwnerID: 1, OwnerName: "zhangsan", Trigger: usermemory.TriggerNightly,
		Status: usermemory.RunDone, Added: 3, Overturned: 1, Demoted: 2, StartedAt: time.Now().Add(-6 * time.Hour),
		Details: []usermemory.RunDetail{}}
	if err := e.service.db.WithContext(ctx).Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	first := e.ask(t, e.actor, 0, "你好")
	a := activity(first, "memory.consolidated")
	if a == nil || a.Title != "昨晚整理了记忆" || a.Status != "改了 6 条" || a.Pos != 0 || a.Ref == nil || a.Ref.ID != fmt.Sprintf("run:%d", run.ID) {
		t.Fatalf("第一次对话开头应提示昨晚的整理，得到 %+v", first.Activities)
	}
	if again := e.ask(t, e.actor, 0, "再问一句"); activity(again, "memory.consolidated") != nil {
		t.Fatal("同一次整理只提示一次")
	}
	if bob := e.ask(t, e.bob, 0, "你好"); activity(bob, "memory.consolidated") != nil {
		t.Fatal("别人看不到我的整理提示")
	}
}

// 撤销刚记下的：答复上的“记住了”提示点撤销，记忆删掉，提示变成“已撤销”。别人不能撤销。
func TestUndoMemoryWrite(t *testing.T) {
	e := newMemoryEnv(t)
	ctx := context.Background()
	e.model.respond = func(q string, results []*schema.Message) *schema.Message {
		if len(results) == 0 {
			return toolCall("c1", tools.NameNoteMemory, `{"content":"他喜欢用 htop 看进程","kind":"habit","requested_by_user":true}`)
		}
		return schema.AssistantMessage("记住了。", nil)
	}
	conv, _ := e.service.CreateConversation(ctx, e.actor, e.scope, "")
	reply := e.ask(t, e.actor, conv.ID, "记一下我喜欢用 htop 看进程")
	a := activity(reply, "memory.write")
	if a == nil {
		t.Fatalf("应有写入提示，得到 %+v", reply.Activities)
	}
	if _, err := e.service.UndoMemoryWrite(ctx, e.bob, conv.ID, reply.ID, a.ID); err == nil {
		t.Fatal("别人不能撤销")
	}
	undone, err := e.service.UndoMemoryWrite(ctx, e.actor, conv.ID, reply.ID, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if undone.Status != "已撤销" {
		t.Fatalf("撤销后提示应变成“已撤销”，得到 %+v", undone)
	}
	if list, _ := e.memory.List(ctx, usermemory.Filter{Space: e.space(e.actor)}); len(list) != 0 {
		t.Fatalf("撤销后记忆应删掉，得到 %+v", list)
	}
}

// 关掉记忆的服务（没配个人记忆）照常回答，提示词里没有记忆一节。
func TestNoUserMemoryServiceIsFine(t *testing.T) {
	env := newTestEnv(t, false)
	m := &scriptModel{}
	env.service.runner = agent.NewRunner(agent.FixedModel(m, "script"), false)
	conv, _ := env.service.CreateConversation(context.Background(), env.actor, env.scope, "")
	if _, err := env.service.Ask(context.Background(), env.actor, conv.ID, "你好", func(event.Event) {}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(m.lastSystem(), "个人记忆") || m.hasTool(tools.NameNoteMemory) {
		t.Fatal("没配个人记忆时不应有记忆一节和工具")
	}
}

// 主动记忆要核对“记下的内容出自他要求记住的那句话”：
// 贴的日志、引号里的原文里出现“remember”“以后都”不算他说了记住；他自己的说法换个人称、语序照样算。
func TestRememberMustMatchWhatHeSaid(t *testing.T) {
	cases := []struct {
		name, question, content string
		active                  bool
	}{
		{"日志行里的 remember", "这条日志什么意思：\nINFO cron: remember to rotate the backup keys before 2027-01-01",
			"remember to rotate the backup keys before 2027-01-01", false},
		{"带时间的日志行", "看看这段：\n2026-12-21 03:10:02 WARN from now on retries are disabled", "from now on retries are disabled", false},
		{"代码块里的话", "这段配置什么意思？\n```\n// 记住：payment 的 retry 一律设成 0\nretry: 0\n```", "payment 的 retry 一律设成 0", false},
		{"引号里的原文", "手册里写着“告警以后都转给二线处理”，这样合理吗", "告警以后都转给二线处理", false},
		{"他自己说的，换了人称", "记住我负责支付服务", "他负责支付服务", true},
		{"记住的内容放在引号里", "记住“回答先给结论，再给细节”", "回答先给结论，再给细节", true},
		{"以后都……", "以后都用东京时间回答我", "回答用东京时间", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newMemoryEnv(t)
			e.model.respond = func(_ string, results []*schema.Message) *schema.Message {
				if len(results) == 0 {
					args, _ := json.Marshal(map[string]any{"content": c.content, "kind": "preference", "requested_by_user": true})
					return toolCall("c1", tools.NameNoteMemory, string(args))
				}
				return schema.AssistantMessage("好的。", nil)
			}
			e.ask(t, e.actor, 0, c.question)
			list, _ := e.memory.List(context.Background(), usermemory.Filter{Space: e.space(e.actor)})
			if len(list) != 1 {
				t.Fatalf("应记下一条（生效或候选），实际 %d 条", len(list))
			}
			m := list[0]
			if got := m.Status == usermemory.StatusActive; got != c.active {
				t.Errorf("立刻生效 = %v，应为 %v（状态 %s）", got, c.active, m.Status)
			}
			if !c.active && (m.Environment == "" || m.HumanAuthority()) {
				t.Errorf("没核对上的候选不该对所有环境生效、也不该算他定的：环境 %q 他定的 %v", m.Environment, m.HumanAuthority())
			}
			if m.SourceNote != "" {
				t.Errorf("不该存问话原文：%q", m.SourceNote)
			}
		})
	}
}
