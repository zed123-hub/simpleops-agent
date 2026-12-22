package chat

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/fileview"
	"github.com/zed123-hub/simpleops-agent/internal/kbapi"
)

// offSwitches 模拟管理员在资源管理里停用了某些内置工具。
type offSwitches map[string]bool

func (o offSwitches) BuiltinDisabled(name string) bool  { return o[name] }
func (offSwitches) ServerDisabled(string) bool          { return false }
func (offSwitches) MCPToolDisabled(string, string) bool { return false }

var _ tools.Switches = offSwitches{}

// 知识库里有相关文档时，提示词里会列出文档标题，提醒模型先检索再回答（不依赖模型自己想起来去查）；
// 标题和问题对得上时记下来，第一步强制检索（lookup.go）。
func TestKnowledgeProbeListsMatchingDocuments(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	for _, doc := range []kbapi.DocumentInput{
		{ProjectID: "demo", Title: "磁盘满处理", Content: "# 磁盘满处理\n\n先用 df -h 找到满的分区，再用 du 找大文件。\n"},
		{ProjectID: "demo", Title: "Pod 反复重启排查", Content: "# Pod 反复重启排查\n\n看 kubectl describe pod 里的 Last State。\n"},
	} {
		if _, err := env.knowledge.CreateDocument(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}

	probe := env.service.probeKnowledge(ctx, env.scope, "主机磁盘满处理", true)
	hint := probe.hint()
	if !strings.Contains(hint, "《磁盘满处理.md》") || !strings.Contains(hint, "search_knowledge") {
		t.Fatalf("应该列出磁盘满处理并提醒先检索：%q", hint)
	}
	if strings.Contains(hint, "Pod") {
		t.Fatalf("不相关的文档不应该列出来：%q", hint)
	}
	if !probe.titleMatch || len(probe.docIDs) != 1 {
		t.Fatalf("“磁盘”出现在标题里，应该算对得上：%+v", probe)
	}
	if p := env.service.probeKnowledge(ctx, env.scope, "df -h 是做什么的", true); p == nil || p.titleMatch {
		t.Fatalf("只碰上正文、标题对不上时只列标题，不算对得上：%+v", p)
	}
	if p := env.service.probeKnowledge(ctx, env.scope, "今天天气怎么样", true); p.hint() != "" {
		t.Fatalf("没有匹配的文档时不应该加提示：%+v", p)
	}
	if p := env.service.probeKnowledge(ctx, env.scope, "主机磁盘满处理", false); p != nil {
		t.Fatalf("本轮没有检索工具（停用或没接知识库）时不应该粗查：%+v", p)
	}
	if p := env.service.probeKnowledge(ctx, env.scope, attachmentOnlyQuestion, true); p != nil {
		t.Fatalf("只发附件时不应该粗查：%+v", p)
	}
}

// 判断“没查知识库就下了结论”：答复说“知识库里没有”、本轮又没检索过；沿用的旧资料不算检索过。
func TestAnsweredWithoutKnowledge(t *testing.T) {
	env := newTestEnv(t, false)
	reused := evidence.Evidence{ID: "E1", Kind: evidence.KindKnowledge, Reused: true}
	searched := evidence.Evidence{ID: "E2", Kind: evidence.KindKnowledge, Status: evidence.StatusEmpty}
	cases := []struct {
		answer string
		items  []evidence.Evidence
		want   bool
	}{
		{"知识库里没有相关文档，下面是通用经验。", nil, true},
		{"没有找到相关的文档。", []evidence.Evidence{reused}, true},
		{"知识库中未找到发布窗口的说明。", []evidence.Evidence{reused, searched}, false},
		{"P1 要 5 分钟内响应 [E1]。", []evidence.Evidence{reused}, false},
		// 只查了 SimpleOps 官方文档不算查过知识库（官方文档是产品说明，不是生产资料）
		{"知识库里没有相关文档。", []evidence.Evidence{{ID: "E3", Kind: evidence.KindProductDoc, Status: evidence.StatusOK}}, true},
		// 英文答复
		{"The knowledge base has no runbook for this, so here is general advice.", nil, true},
		{"I couldn't find any relevant documents in the knowledge base.", nil, true},
		{"No relevant documents were found; below is general experience.", []evidence.Evidence{reused}, true},
		{"Nothing found in the knowledge base about the release window.", []evidence.Evidence{searched}, false},
		{"P1 must be answered within 5 minutes [E1]. The knowledge base runbook says so.", []evidence.Evidence{reused}, false},
	}
	for _, c := range cases {
		if got := env.service.answeredWithoutKnowledge(c.answer, c.items, true); got != c.want {
			t.Errorf("%q：得到 %v，应为 %v", c.answer, got, c.want)
		}
	}
	if env.service.answeredWithoutKnowledge("知识库里没有。", nil, false) {
		t.Error("本轮没有检索工具（停用或没接知识库）时不算")
	}
}

// 没检索就说“知识库里没有”：答复照常保存、不清屏重答，来源里标出来；
// 用户点“查知识库再答”时第一步强制检索。
func TestUncheckedKnowledgeClaimIsMarkedNotRetried(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	log := &eventLog{}
	reply, err := env.service.Ask(ctx, env.actor, conv.ID, "知识库有没有讲过发布窗口？", log.sink)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply.Content, "通用经验") || len(reply.Steps) != 0 {
		t.Fatalf("答复应该原样保留，不再自动重答：%q %+v", reply.Content, reply.Steps)
	}
	if reply.Sources == nil || !reply.Sources.KnowledgeUnchecked {
		t.Fatalf("来源里应该标出“这个结论没查知识库”：%+v", reply.Sources)
	}
	for _, e := range log.events {
		if e.Type == event.TypeDraftReset {
			t.Fatal("不应该再通知页面清空答复")
		}
	}

	// 点了“查知识库再答”：第一步就检索知识库
	snapshot, events, unsubscribe, err := env.service.StartAndSubscribe(ctx, env.actor, conv.ID,
		"查知识库再答：知识库有没有讲过发布窗口？", AskOptions{ForceKnowledge: true})
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	_ = snapshot
	for e := range events {
		if e.Type == event.TypeDone {
			break
		}
	}
	second := lastAssistant(t, env, conv.ID)
	if len(second.Steps) == 0 || second.Steps[0].Tool != tools.NameSearchKnowledge {
		t.Fatalf("第一步应该是检索知识库：%+v", second.Steps)
	}
	if second.Sources == nil || second.Sources.KnowledgeUnchecked {
		t.Fatalf("检索过了就不再标：%+v", second.Sources)
	}
}

// 只发附件：当新话题，交给模型的是“先说附件是什么、问要做什么”，不是“请看附件。”，
// 也不会强制查知识库、不会标“没查知识库”。
func TestAttachmentOnlyIsNewTopic(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	att, err := env.service.UploadAttachment(ctx, env.actor, AttachmentInput{ConversationID: &conv.ID, Name: "deploy.sh",
		File: fileview.UploadedFile{Data: []byte("#!/bin/sh\necho deploy\n")}})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, events, unsubscribe, err := env.service.StartAndSubscribe(ctx, env.actor, conv.ID, "", AskOptions{AttachmentIDs: []uint{att.ID}})
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	_ = snapshot
	for e := range events {
		if e.Type == event.TypeDone {
			break
		}
	}
	reply := lastAssistant(t, env, conv.ID)
	if len(reply.Steps) != 0 || (reply.Sources != nil && reply.Sources.KnowledgeUnchecked) {
		t.Fatalf("只发附件时不调用工具、不标没查知识库：%+v %+v", reply.Steps, reply.Sources)
	}
}

// lastAssistant 读会话里最新的一条答复。
func lastAssistant(t *testing.T, env *testEnv, conversationID uint) *Message {
	t.Helper()
	var m Message
	if err := env.service.db.Where("conversation_id = ? AND role = ?", conversationID, RoleAssistant).Order("id DESC").First(&m).Error; err != nil {
		t.Fatal(err)
	}
	return &m
}

// 前几轮引用过的资料带到本轮：重新登记成本轮证据（标记沿用、保留当时的查询时间），
// 写进提示词，历史答复里的旧编号换成新编号，没引用过的、不存在的编号去掉。
func TestCarryEvidenceFromRecentReplies(t *testing.T) {
	queried := time.Date(2026, 12, 9, 8, 3, 0, 0, time.UTC)
	kb := evidence.Evidence{ID: "E1", Kind: evidence.KindKnowledge, Title: "知识库：主机清单", Status: evidence.StatusOK,
		Summary: "第 1 版，主机清单!A3:H22：| web07 | 91% |", Detail: "| 主机名 | 磁盘使用率 |\n| web07 | 91% |", QueriedAt: queried,
		Knowledge: &evidence.KnowledgeRef{DocumentID: 8, VersionNo: 1, ChunkSeq: 1, Locator: `sheet="主机清单" range="A3:H22"`,
			FileName: "主机清单.xlsx", Path: "/运维手册/主机清单.xlsx"}}
	prom := evidence.Evidence{ID: "E2", Kind: evidence.KindPrometheus, Title: "CPU 使用率", Status: evidence.StatusOK,
		Query: "node_load1", Summary: "最新 33%", QueriedAt: queried}
	unused := evidence.Evidence{ID: "E3", Kind: evidence.KindCommand, Title: "df -h", Status: evidence.StatusOK, QueriedAt: queried}
	older := Message{ID: 2, Role: RoleAssistant, Content: "web07 91% [E1]。",
		Sources: &evidence.SourceReport{Items: []evidence.Evidence{kb}, Cited: []string{"E1"}}}
	latest := Message{ID: 4, Role: RoleAssistant, Content: "CPU 33% [E2]，web07 91% [E1]，另见 [E9]。",
		Sources: &evidence.SourceReport{Items: []evidence.Evidence{kb, prom, unused}, Cited: []string{"E2", "E1"}}}

	recorder := evidence.NewRecorder()
	carried := carryEvidence([]Message{latest, {ID: 3, Role: RoleUser}, older}, recorder, time.UTC)
	items := recorder.All()
	if len(items) != 2 || !items[0].Reused || !items[1].Reused || items[0].Kind != evidence.KindPrometheus || !items[1].QueriedAt.Equal(queried) {
		t.Fatalf("应该按引用顺序带过来两条（同一段只登记一次、没引用的不带）：%+v", items)
	}
	if got := remapEvidenceRefs(latest.Content, carried.Refs[4]); got != "CPU 33% [E1]，web07 91% [E2]，另见。" {
		t.Fatalf("最近的答复编号换错了：%q", got)
	}
	if got := remapEvidenceRefs(older.Content, carried.Refs[2]); got != "web07 91% [E2]。" {
		t.Fatalf("更早的答复里同一段也应该换成同一个新编号：%q", got)
	}
	for _, want := range []string{"## 本会话之前查到的资料", "### [E2] 知识库：主机清单（上一轮 08:03 查到）", "| web07 | 91% |", "知识库路径：/运维手册/主机清单.xlsx", "### [E1] CPU 使用率", "查询：node_load1", "search_knowledge"} {
		if !strings.Contains(carried.Prompt, want) {
			t.Fatalf("提示词里应该有 %q：\n%s", want, carried.Prompt)
		}
	}
	if empty := carryEvidence([]Message{latest}, nil, nil); empty.Prompt != "" || len(empty.Refs) != 0 {
		t.Fatal("没有记录器时不带资料")
	}
}

// 第二轮问到第一轮查过的内容：上一轮引用过的证据作为“沿用”带到本轮（提示词里有，历史答复里是新编号）；
// 第二轮答复没用上，答完整理来源时就去掉（来源里不留“之前查到、本轮没有用上的”），下一轮仍然能从第一轮带过来。
func TestSecondTurnCarriesCitedEvidence(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	first, err := env.service.Ask(ctx, env.actor, conv.ID, "CPU 使用率怎么样？", (&eventLog{}).sink)
	if err != nil || len(first.Sources.Cited) == 0 {
		t.Fatalf("第一轮应该引用了查询结果：%+v %v", first.Sources, err)
	}
	second, err := env.service.Ask(ctx, env.actor, conv.ID, "你能做什么？", (&eventLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Sources.Items) != 0 {
		t.Fatalf("第二轮答复没引用沿用的证据，来源里不应该留着：%+v", second.Sources.Items)
	}
	if !second.Sources.Unknown {
		t.Fatalf("第二轮答复没引用沿用的证据，来源应该算未知：%+v", second.Sources)
	}
	recorder := evidence.NewRecorder()
	prompt, history, err := env.service.memoryContext(ctx, conv, math.MaxInt32, recorder, 0)
	if err != nil || !strings.Contains(prompt, "本会话之前查到的资料") {
		t.Fatalf("记忆里应该带上之前查到的资料：%v\n%s", err, prompt)
	}
	if !strings.Contains(history[1].Content, "[E1]") {
		t.Fatalf("第一轮答复里的编号应该换成本轮的：%q", history[1].Content)
	}
}

// 历史答复里的 [E编号] 要去掉：编号只在当轮有效，留着模型会照抄，来源里就成了“编号不存在”。
func TestHistoryDropsOldEvidenceRefs(t *testing.T) {
	got := stripEvidenceRefs("`/` 已用 **40%** [E3][E2]，日志 71.1M [E12]。")
	if want := "`/` 已用 **40%**，日志 71.1M。"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	env := newTestEnv(t, false)
	ctx := context.Background()
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	reply, err := env.service.Ask(ctx, env.actor, conv.ID, "CPU 使用率怎么样？", (&eventLog{}).sink)
	if err != nil || !strings.Contains(reply.Content, "[E") {
		t.Fatalf("演示模型的答复应该带证据编号：%v %v", reply, err)
	}
	_, history, err := env.service.memoryContext(ctx, conv, math.MaxInt32, nil, 0)
	if err != nil || len(history) != 2 {
		t.Fatalf("应该有一问一答两条历史：%v %v", history, err)
	}
	if strings.Contains(history[1].Content, "[E") {
		t.Fatalf("历史答复里不应该再有证据编号：%q", history[1].Content)
	}
}

// 沿用的官方文档单独成组，排在生产资料后面，并写明不是本环境的资料。
func TestCarriedProductDocsAreGroupedSeparately(t *testing.T) {
	queried := time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC)
	doc := evidence.Evidence{ID: "E1", Kind: evidence.KindProductDoc, Title: "SimpleOps 官方文档：MCP 接入", Status: evidence.StatusOK,
		Summary: "v0.8.2 · GitHub", Detail: "在资源管理里选模板。", QueriedAt: queried,
		ProductDoc: &evidence.ProductDocRef{Page: "resources-mcp", Version: "v0.8.2", Source: "online", SourceLabel: "GitHub"}}
	kb := evidence.Evidence{ID: "E2", Kind: evidence.KindKnowledge, Title: "知识库：值班手册", Status: evidence.StatusOK,
		Summary: "第 1 版，第 1-3 行：值班电话", Detail: "值班电话 1234", QueriedAt: queried}
	reply := Message{ID: 2, Role: RoleAssistant, Content: "据官方文档 [E1]，值班见 [E2]。",
		Sources: &evidence.SourceReport{Items: []evidence.Evidence{doc, kb}, Cited: []string{"E1", "E2"}}}

	carried := carryEvidence([]Message{reply}, evidence.NewRecorder(), time.UTC)
	group := strings.Index(carried.Prompt, "以下是 SimpleOps 官方文档")
	kbAt := strings.Index(carried.Prompt, "知识库：值班手册")
	docAt := strings.Index(carried.Prompt, "SimpleOps 官方文档：MCP 接入")
	if group < 0 || kbAt < 0 || docAt < 0 || !(kbAt < group && group < docAt) {
		t.Fatalf("生产资料在前，官方文档在后面单独一组：\n%s", carried.Prompt)
	}
	if !strings.Contains(carried.Prompt, "（v0.8.2 · GitHub）") || !strings.Contains(carried.Prompt, "不是本环境的资料") {
		t.Fatalf("官方文档要写明版本、来源和“不是本环境的资料”：\n%s", carried.Prompt)
	}
}
