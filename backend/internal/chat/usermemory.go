package chat

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
	"github.com/zed123-hub/simpleops-agent/internal/usermemory"
)

// 本文件把个人记忆（usermemory 包，docs/design/32-个人记忆.md）接进对话。规矩：
//
//   - 记忆按人隔离：一轮回答只用、只写提问人自己的记忆，别人的永远看不到；
//   - 只有个人会话用：故障调查全队共看，任务、自动调查没人看着，都不用也不写个人记忆，也不能纠正；
//     故障的经验走人审进知识库，不走个人记忆；
//   - 记忆是用来让回答更合他的习惯的，不是项目事实的来源：提示词写明“只是他说过的线索，现状现查，项目事实以知识库为准”；
//     只引用记忆、没查任何东西的答复，来源照样是“未知”；
//   - 记忆不改变任何权限：工具从不读记忆，只读规则、工具开关、上限都不看它。
//
// 一轮回答里个人记忆出现在这几处：
//
//  1. 系统提示词里的小索引（prompts/chat/user-memory.tmpl）：固定的在前，其余按权重，约 1500 token 以内；
//  2. 两个工具：note_memory 记一笔、search_memory 查记忆（agent/tools/memory_tools.go）；
//  3. 答复里的 [M编号]：程序核对过是他自己现在还算数的记忆才留下，单独列进来源，别的去掉；
//  4. 小字提示（event.Activity）：记住了 / 记了一笔候选 / 没记住 / 收到纠正 / 用到 N 条记忆 / 昨晚整理了记忆。
//
// “说了记住”的判断有两道：模型要把 requested_by_user 设成 true，问话里也要真有“记住”“以后都按”这类说法（rememberIntent）。
// 只有模型说了不算（问话里没有就只进候选），免得日志、附件里的一句话让模型自己写下立刻生效的记忆。

// 小字提示的种类（event.Activity.Type）。多 Agent 的提示用 agent.* 开头。
const (
	activityMemoryWrite        = "memory.write"
	activityMemoryRecall       = "memory.recall"
	activityMemoryCompact      = "memory.compact"
	activityMemoryConsolidated = "memory.consolidated"
	// activityRefMemory 是这些提示点开以后去的地方：右侧面板的“记忆”页签。
	// Ref.ID 写成 memory:12（一条记忆）、memories:12,15（用到的几条）、fold:会话:3（一次会话压缩）、run:5（一次整理）。
	activityRefMemory = "memory"
)

// 写入提示的状态。
const (
	memoryStatusActive    = "已生效"
	memoryStatusCandidate = "今晚整理"
	memoryStatusUndone    = "已撤销"
)

// memoryIndexTokens 是提示词里个人记忆小索引的 token 预算，memoryIndexLimit 是最多看多少条候选。
const (
	memoryIndexTokens = 1500
	memoryIndexLimit  = 80
	memorySearchLimit = 8
	// memoryTitleRunes 是小字提示里引用记忆内容最多几个字。
	memoryTitleRunes = 40
)

// rememberIntent 是问话里“要你记住”的说法。只收明确要求记住的说法：“以后就”“note that”这类日常词
// 在贴的日志、文档里太常见，不算。
var rememberIntent = regexp.MustCompile(`(?i)(记住|记一下|记下来|记下|帮我记|别忘了|不要忘|以后记得|以后(都|请|一律|统一)|今后(都|请|一律)|\bremember\b|\bkeep in mind\b|\bfrom now on\b)`)

// pastedLine 认出问话里贴进来的日志、命令输出：以时间、日期、日志级别、提示符开头的行，引用行（>）。
// 这些行里的“remember”“以后都”不是他说的话。日期认这几种行首：2026-12-21、03:10:02、
// syslog 的“Dec 21 03:10:02”、带优先级的“<13>”、klog 的“I1221 03:10:02”。
var pastedLine = regexp.MustCompile(`(?i)^\s*(>|\$ |# |<\d{1,3}>|\d{4}[-/]\d{2}[-/]\d{2}|\d{2}:\d{2}:\d{2}|` +
	`(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+\d{1,2}\s+\d{1,2}:\d{2}|` +
	`[iwef]\d{4}\s+\d{1,2}:\d{2}|` +
	`\[?(trace|debug|info|notice|warn|warning|error|err|fatal|crit|critical)\b)`)

// quotedSpan 是引号里的一段（“……”「……」"……"）：贴来的原文常放在引号里。
var quotedSpan = regexp.MustCompile(`“[^”]*”|「[^」]*」|"[^"\n]*"`)

// sentenceSplit 按句子切问话。
var sentenceSplit = regexp.MustCompile(`[。！？!?；;\n]+`)

// rememberRequest 看他这一轮有没有要求记住，并给出主动记忆内容要对得上的“他自己的话”。
//
// 只看他自己打的字：代码块、贴的日志行不算；“记住”这类说法要在引号外面（引号里的多半是贴来的原文）。
// 他要求了记住时，返回他自己打的全部句子：先说事、再说“记住这个”是最常见的说法，
// 所以不只看含“记住”的那一句。引号里的内容只在含“记住”的那一句里算他的话（“记住‘回答先给结论’”），
// 别的句子里引号里的原文不算。没有要求记住时返回空。
func rememberRequest(question string) []string {
	var lines []string
	fenced := false
	for _, line := range strings.Split(question, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			continue
		}
		if fenced || pastedLine.MatchString(line) {
			continue
		}
		lines = append(lines, line)
	}
	var own []string
	asked := false
	for _, sentence := range sentenceSplit.Split(strings.Join(lines, "\n"), -1) {
		bare := quotedSpan.ReplaceAllString(sentence, "")
		if rememberIntent.MatchString(bare) {
			asked = true
			own = append(own, sentence)
		} else if strings.TrimSpace(bare) != "" {
			own = append(own, bare)
		}
	}
	if !asked {
		return nil
	}
	return own
}

// memoryRefPattern 匹配答复里的个人记忆编号，例如 [M12]。
var memoryRefPattern = regexp.MustCompile(`\[M(\d+)\]`)

// memoryRefStrip 去掉编号时连前面的一个空白一起去掉。
var memoryRefStrip = regexp.MustCompile(`\s?\[M\d+\]`)

// stripMemoryRefs 去掉文字里的个人记忆编号（历史答复带进本轮时、不用记忆的会话里）。
func stripMemoryRefs(text string) string { return memoryRefStrip.ReplaceAllString(text, "") }

// turnMemory 是一轮回答里提问人的个人记忆，实现 tools.Memory。只在个人会话、有账号、环境打开了记忆时才有。
type turnMemory struct {
	store      *usermemory.Service
	space      usermemory.Space
	conv       *Conversation
	questionID uint
	said       []string // 他这一轮要求记住时他自己打的话（rememberRequest）；空表示没要求记住
	publish    event.Sink

	mu    sync.Mutex
	notes int // 这一轮已经记了几笔（被挡下的也算，免得模型反复试）
}

var _ tools.Memory = (*turnMemory)(nil)

// turnMemoryFor 判断这一轮用不用个人记忆，用的话准备好。
func (s *Service) turnMemoryFor(ctx context.Context, conv *Conversation, t *liveTurn, limits agent.Limits,
	question *Message, publish event.Sink) *turnMemory {
	store := s.opts.UserMemory
	if store == nil || conv.Kind != KindChat || t.askedByID == nil || *t.askedByID == 0 || limits.AlwaysUnattended() {
		return nil
	}
	scope := inventory.Scope{ProjectID: conv.ProjectID, Environment: conv.Environment}
	if !store.Enabled(ctx, scope) {
		return nil
	}
	return &turnMemory{
		store: store, conv: conv, questionID: question.ID,
		space:   usermemory.Space{Scope: scope, OwnerID: *t.askedByID, OwnerName: t.askedBy},
		said:    rememberRequest(question.Content),
		publish: publish,
	}
}

// indexPrompt 是系统提示词里的个人记忆小索引；他还没有记忆时为空。
func (m *turnMemory) indexPrompt(ctx context.Context) string {
	list, err := m.store.Index(ctx, m.space, memoryIndexLimit)
	if err != nil {
		log.Printf("会话 #%d：读个人记忆失败，这一轮不带记忆：%v", m.conv.ID, err)
		return ""
	}
	if len(list) == 0 {
		return ""
	}
	type item struct {
		ID      uint
		Kind    string
		Content string
		Common  bool
	}
	data := struct {
		Owner string
		Items []item
		More  int
	}{Owner: m.space.OwnerName}
	used := 0
	for i, mem := range list {
		cost := agent.EstimateTokens(mem.Content) + 8
		if used+cost > memoryIndexTokens && len(data.Items) > 0 {
			data.More = len(list) - i
			break
		}
		used += cost
		data.Items = append(data.Items, item{ID: mem.ID, Kind: usermemory.KindName(mem.Kind), Content: mem.Content, Common: mem.Environment == ""})
	}
	return prompts.Render("chat/user-memory.tmpl", data)
}

// showConsolidation 昨晚整理过这个人的记忆（有改动）时，在这一轮答复开头提示一次。
func (m *turnMemory) showConsolidation(ctx context.Context) {
	run, err := m.store.TakeUnseenRun(ctx, m.space)
	if err != nil {
		log.Printf("会话 #%d：读整理日志失败：%v", m.conv.ID, err)
		return
	}
	if run == nil {
		return
	}
	// 标题固定、状态只写改了几条（新增、合并、推翻、降权各几条点开右侧看），界面翻译时好对上
	changed := run.Added + run.Merged + run.Overturned + run.Demoted
	m.publish(event.Event{Type: event.TypeActivity, Data: event.Activity{
		ID: fmt.Sprintf("memory-run-%d", run.ID), Type: activityMemoryConsolidated, Direction: event.DirectionOut,
		Title: "昨晚整理了记忆", Status: fmt.Sprintf("改了 %d 条", changed),
		Ref: &event.ActivityRef{Kind: activityRefMemory, ID: fmt.Sprintf("run:%d", run.ID)}, Pos: event.PosStart,
	}})
}

// Note 是 note_memory：记一笔。
func (m *turnMemory) Note(ctx context.Context, note tools.MemoryNote) tools.MemoryResult {
	limit := m.store.Config().NotesPerTurn
	m.mu.Lock()
	if m.notes >= limit {
		m.mu.Unlock()
		return tools.MemoryResult{Status: string(evidence.StatusDenied), Summary: fmt.Sprintf("这一轮已经记了 %d 条，不再记了", limit)}
	}
	m.notes++
	seq := m.notes
	m.mu.Unlock()

	// 立刻生效要同时满足：模型说是他要求记住的，他这一轮确实说了“记住”，而且记下的内容出自他自己打的话。
	// 只差内容对不上（比如被日志、工具结果里的话带偏）时只进候选，晚上整理员再看。
	requested := note.RequestedByUser && len(m.said) > 0 && usermemory.Covers(note.Content, m.said...)
	// 纠正只来自答复下面的“纠正”按钮：模型记的“纠正”一律记成他说过的情况
	kind := note.Kind
	if kind == usermemory.KindCorrection {
		kind = usermemory.KindContext
	}
	// 出处只记会话和消息编号（本人点开能跳回去），不存问话原文：原文里可能顺带贴了密码
	owner := m.space.OwnerID
	source := usermemory.Source{Kind: usermemory.SourceConversation, ConversationID: m.conv.ID, MessageID: m.questionID,
		ConversationKind: m.conv.Kind, OwnerID: &owner}
	res, err := m.store.Write(ctx, usermemory.NewMemory{
		Space: m.space, Kind: kind, Content: note.Content, Author: usermemory.AuthorAgent, AuthorName: "Agent",
		UserRequested: requested, Candidate: !requested, Source: source,
	})
	id := fmt.Sprintf("memory-note-%d", seq)
	if err != nil {
		reason := rejectReason(err)
		if note.RequestedByUser {
			// 用户要记的没记住：说明原因，不带原话（可能就是一句凭据）
			m.publish(event.Event{Type: event.TypeActivity, Data: event.Activity{
				ID: id, Type: activityMemoryWrite, Direction: event.DirectionOut, Title: "没记住这句话", Status: reason}})
		}
		if !errors.Is(err, usermemory.ErrRejected) {
			log.Printf("会话 #%d：记一笔失败：%v", m.conv.ID, err)
			return tools.MemoryResult{Status: string(evidence.StatusError), Summary: "没记下：" + reason}
		}
		return tools.MemoryResult{Status: string(evidence.StatusDenied), Summary: "没记下：" + reason}
	}
	mem := res.Memory
	title, status, summary := "记了一笔候选：", memoryStatusCandidate, "已记进候选，今晚整理时决定留不留"
	if mem.Status == usermemory.StatusActive {
		title, status, summary = "记住了：", memoryStatusActive, "已记住，立刻生效"
	}
	if note.RequestedByUser && !requested && mem.Status != usermemory.StatusActive {
		summary += "（这句话和他这一轮要求记住的话对不上，先进候选；要立刻生效，记下的内容要用他自己的说法）"
	}
	if res.Existing {
		summary += "（以前记过同样的话，更新了时间）"
	}
	m.publish(event.Event{Type: event.TypeActivity, Data: event.Activity{
		ID: id, Type: activityMemoryWrite, Direction: event.DirectionOut,
		Title: title + clipTitle(mem.Content), Status: status,
		Ref: &event.ActivityRef{Kind: activityRefMemory, ID: fmt.Sprintf("memory:%d", mem.ID)},
	}})
	return tools.MemoryResult{Status: string(evidence.StatusOK), Summary: summary, Memories: []tools.MemoryItem{memoryItem(*mem)}}
}

// Search 是 search_memory：按关键词查他自己的记忆。
func (m *turnMemory) Search(ctx context.Context, query string) tools.MemoryResult {
	hits, err := m.store.Search(ctx, m.space, query, memorySearchLimit)
	if err != nil {
		log.Printf("会话 #%d：查记忆失败：%v", m.conv.ID, err)
		return tools.MemoryResult{Status: string(evidence.StatusError), Summary: "查记忆失败"}
	}
	if len(hits) == 0 {
		return tools.MemoryResult{Status: string(evidence.StatusEmpty), Summary: "没有相关的记忆"}
	}
	out := tools.MemoryResult{Status: string(evidence.StatusOK), Summary: fmt.Sprintf("找到 %d 条相关的记忆（只是他说过的线索，不是证据）", len(hits))}
	for _, h := range hits {
		out.Memories = append(out.Memories, memoryItem(h.Memory))
	}
	return out
}

// cite 核对答复里的 [M编号]：是提问人自己现在还算数的记忆才留下，列进来源；别的（编的、别人的、删掉的、候选）去掉。
// 不用记忆的回答（m 为空）全部去掉。
func (m *turnMemory) cite(ctx context.Context, content string) (string, []evidence.MemoryUse) {
	matches := memoryRefPattern.FindAllStringSubmatch(content, -1)
	if len(matches) == 0 {
		return content, nil
	}
	if m == nil {
		return stripMemoryRefs(content), nil
	}
	var ids []uint
	seen := map[uint]bool{}
	for _, match := range matches {
		n, err := strconv.ParseUint(match[1], 10, 64)
		if err != nil || seen[uint(n)] {
			continue
		}
		seen[uint(n)] = true
		ids = append(ids, uint(n))
	}
	list, err := m.store.Lookup(ctx, m.space, ids)
	if err != nil {
		log.Printf("会话 #%d：核对记忆编号失败：%v", m.conv.ID, err)
	}
	byID := map[uint]usermemory.Memory{}
	for _, mem := range list {
		byID[mem.ID] = mem
	}
	var uses []evidence.MemoryUse
	for _, id := range ids {
		if mem, ok := byID[id]; ok {
			uses = append(uses, evidence.MemoryUse{ID: mem.ID, Kind: mem.Kind, Content: mem.Content})
		}
	}
	content = memoryRefStrip.ReplaceAllStringFunc(content, func(ref string) string {
		match := memoryRefPattern.FindStringSubmatch(ref)
		if n, err := strconv.ParseUint(match[1], 10, 64); err == nil {
			if _, ok := byID[uint(n)]; ok {
				return ref
			}
		}
		return ""
	})
	return content, uses
}

// showRecall 答复用到了记忆时，在开头提示“用到 N 条记忆”，点开看是哪几条。
func showRecall(publish event.Sink, uses []evidence.MemoryUse) {
	if len(uses) == 0 {
		return
	}
	ids := make([]string, 0, len(uses))
	for _, u := range uses {
		ids = append(ids, strconv.FormatUint(uint64(u.ID), 10))
	}
	publish(event.Event{Type: event.TypeActivity, Data: event.Activity{
		ID: "memory-recall", Type: activityMemoryRecall, Direction: event.DirectionOut,
		Title: fmt.Sprintf("用到 %d 条记忆", len(uses)),
		Ref:   &event.ActivityRef{Kind: activityRefMemory, ID: "memories:" + strings.Join(ids, ",")}, Pos: event.PosStart,
	}})
}

// memoryItem 是交给模型的一条记忆。
func memoryItem(m usermemory.Memory) tools.MemoryItem {
	return tools.MemoryItem{ID: fmt.Sprintf("M%d", m.ID), Kind: usermemory.KindName(m.Kind), Content: m.Content, AllEnvironments: m.Environment == ""}
}

// rejectReason 是没记下的原因（给人看的那一半）。
func rejectReason(err error) string {
	msg := err.Error()
	if errors.Is(err, usermemory.ErrRejected) {
		msg = strings.TrimPrefix(msg, usermemory.ErrRejected.Error()+"：")
	}
	return msg
}

// clipTitle 把记忆内容截成小字提示里放得下的长度。
func clipTitle(text string) string {
	if utf8.RuneCountInString(text) <= memoryTitleRunes {
		return text
	}
	return string([]rune(text)[:memoryTitleRunes]) + "…"
}

// ---------- 纠正、撤销 ----------

// ErrMemoryOff 表示这里用不了个人记忆。
var ErrMemoryOff = errors.New("这个环境没有打开个人记忆")

// ErrNotPersonal 表示会话不是个人会话：故障调查、任务里的答复不进个人记忆。
var ErrNotPersonal = errors.New("故障调查、任务里的答复不进个人记忆：要纠正结论请写进调查结论，经验请写进知识库")

// CorrectMessage 是答复下面的“纠正”：把他的纠正记成个人记忆（立刻生效，权重最高），被纠正的答复上加一条“收到纠正”的小字提示。
// 只有会话主人能纠正（个人会话本来只有主人能打开），故障调查、任务里的答复不能纠正。
// 返回记下的记忆和答复上加的那条提示（页面直接换上，不用重新载入）。
func (s *Service) CorrectMessage(ctx context.Context, a Actor, conversationID, messageID uint, content string) (*usermemory.Memory, event.Activity, error) {
	var none event.Activity
	content = strings.TrimSpace(content)
	if content == "" {
		return nil, none, fmt.Errorf("%w：纠正的内容是空的", usermemory.ErrRejected)
	}
	if a.UserID == 0 {
		return nil, none, usermemory.ErrNoOwner
	}
	conv, err := s.conversationFor(ctx, a, conversationID)
	if err != nil {
		return nil, none, err
	}
	if conv.Kind != KindChat {
		return nil, none, ErrNotPersonal
	}
	store := s.opts.UserMemory
	scope := inventory.Scope{ProjectID: conv.ProjectID, Environment: conv.Environment}
	if store == nil || !store.Enabled(ctx, scope) {
		return nil, none, ErrMemoryOff
	}
	var msg Message
	if err := s.db.WithContext(ctx).Where("id = ? AND conversation_id = ? AND role = ?", messageID, conv.ID, RoleAssistant).
		Take(&msg).Error; err != nil {
		return nil, none, ErrMessageNotFound
	}
	owner := a.UserID
	res, err := store.Write(ctx, usermemory.NewMemory{
		Space: usermemory.Space{Scope: scope, OwnerID: owner, OwnerName: a.Name},
		Kind:  usermemory.KindCorrection, Content: content, Author: usermemory.AuthorHuman, AuthorName: a.Name,
		Source: usermemory.Source{Kind: usermemory.SourceConversation, ConversationID: conv.ID, MessageID: msg.ID,
			ConversationKind: conv.Kind, OwnerID: &owner},
	})
	if err != nil {
		return nil, none, err
	}
	mem := res.Memory
	added, err := s.SetMessageActivity(ctx, conv.ID, msg.ID, event.Activity{
		ID: fmt.Sprintf("memory-correction-%d", mem.ID), Type: activityMemoryWrite, Direction: event.DirectionOut,
		Title: "收到纠正：" + clipTitle(mem.Content), Status: memoryStatusActive,
		Ref: &event.ActivityRef{Kind: activityRefMemory, ID: fmt.Sprintf("memory:%d", mem.ID)},
		Pos: utf8.RuneCountInString(msg.Content), // 放在答复末尾
	})
	if err != nil {
		log.Printf("会话 #%d：纠正已记下，但答复上的提示没加上：%v", conv.ID, err)
	}
	return mem, added, nil
}

// UndoMemoryWrite 是答复上“记住了 / 记了一笔候选 / 收到纠正”提示里的“撤销”：删掉那条记忆（和在记忆页上删一样，
// 整理员不会再记回来），提示变成“已撤销”。只有会话主人能撤销。
func (s *Service) UndoMemoryWrite(ctx context.Context, a Actor, conversationID, messageID uint, activityID string) (event.Activity, error) {
	if a.UserID == 0 {
		return event.Activity{}, usermemory.ErrNoOwner
	}
	conv, err := s.conversationFor(ctx, a, conversationID)
	if err != nil {
		return event.Activity{}, err
	}
	var msg Message
	if err := s.db.WithContext(ctx).Where("id = ? AND conversation_id = ? AND role = ?", messageID, conv.ID, RoleAssistant).
		Take(&msg).Error; err != nil {
		return event.Activity{}, ErrMessageNotFound
	}
	var found *event.Activity
	for i := range msg.Activities {
		if msg.Activities[i].ID == activityID {
			found = &msg.Activities[i]
		}
	}
	if found == nil || found.Type != activityMemoryWrite || found.Ref == nil || !strings.HasPrefix(found.Ref.ID, "memory:") {
		return event.Activity{}, errors.New("这条提示不是记下的记忆，不能撤销")
	}
	if found.Status == memoryStatusUndone {
		return *found, nil
	}
	memID, err := strconv.ParseUint(strings.TrimPrefix(found.Ref.ID, "memory:"), 10, 64)
	if err != nil {
		return event.Activity{}, errors.New("这条提示不是记下的记忆，不能撤销")
	}
	store := s.opts.UserMemory
	if store == nil {
		return event.Activity{}, ErrMemoryOff
	}
	// 已经在记忆页上删掉了也算撤销成功；别人的记忆按“不存在”处理（Delete 只删本人的）
	if _, err := store.Delete(ctx, conv.ProjectID, a.UserID, uint(memID)); err != nil && !errors.Is(err, usermemory.ErrNotFound) {
		return event.Activity{}, err
	}
	undone := *found
	undone.Status = memoryStatusUndone
	return s.SetMessageActivity(ctx, conv.ID, msg.ID, undone)
}
