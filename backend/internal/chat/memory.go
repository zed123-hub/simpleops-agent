package chat

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/background"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// 本文件是会话的记忆：每次提问发给模型的是“较早内容的摘要 + 最近的原话”。
//
//   - 最近的原话：从最新的消息往前取，直到估算的 token 用完 RecentTokens（不再固定条数）。
//     只带文字，不带当时的工具结果（运维数据会过时，需要时让模型重新查），并去掉 [E编号]。
//   - 摘要：会话变长、未压缩的消息超过 RecentTokens 时，在回答结束后于后台把较早的几条并进摘要
//     （滚动更新：旧摘要 + 新挤出去的消息 → 新摘要），压到只剩约 6 成预算，避免每轮都要重新摘要。
//     摘要写目标、对象、结论、决定和未完成事项，数字注明是几点查到的，并提醒现状要重新查。
//   - 原消息一条都不删，页面照常显示，只在已经并进摘要的位置画一条分隔线，可以点开看摘要。
//
// 摘要用这个会话选的模型生成（和回答同一个模型），消耗的 token 记进用量（类型 memory）。
// 生成失败只写日志：下一轮照常回答，只是更早的原话不在上下文里（和以前固定条数时一样）。

// MemoryConfig 是记忆的设置（config.yaml 的 agent.memory）。
type MemoryConfig struct {
	// RecentTokens 是发给模型的最近原话最多多少 token（估算）。默认 8000。
	RecentTokens int
	// SummaryChars 是摘要最多多少字。默认 1200。
	SummaryChars int
}

// 每条消息并进摘要时最多取多少字（很长的答复只取开头和结尾，避免摘要请求本身太大）。
const foldMessageChars = 4000

// withDefaults 补上默认值。
func (c MemoryConfig) withDefaults() MemoryConfig {
	if c.RecentTokens <= 0 {
		c.RecentTokens = 8000
	}
	if c.SummaryChars <= 0 {
		c.SummaryChars = 1200
	}
	return c
}

// memoryContext 准备本轮的记忆：摘要和“之前查到的资料”（写进系统提示词）、最近的原话（作为对话历史）。
// beforeID 是本轮问题的编号，只取它之前的消息。recorder 是本轮的证据记录器：最近几条答复引用过的证据
// 会登记进去（见 carry.go），历史答复里的编号换成本轮的；为 nil 时不带资料，历史答复里的编号全部去掉。
// budget 是最近原话的 token 预算（recentBudget），0 表示用配置的默认值。
func (s *Service) memoryContext(ctx context.Context, conv *Conversation, beforeID uint, recorder *evidence.Recorder, budget int) (string, []*schema.Message, error) {
	var recent []Message
	err := s.db.WithContext(ctx).
		Where("conversation_id = ? AND id > ? AND id < ? AND content <> ''", conv.ID, conv.MemoryUntil, beforeID).
		Order("id DESC").Limit(400).
		Find(&recent).Error
	if err != nil {
		return "", nil, fmt.Errorf("读取历史消息失败: %w", err)
	}

	// 从最新的往前取，直到用完预算。至少带上最近一轮（哪怕它本身就超了预算）。
	if budget <= 0 {
		budget = s.memory.RecentTokens
	}
	used, keep := 0, 0
	for i, m := range recent {
		cost := agent.EstimateTokens(m.Content)
		if used+cost > budget && i >= 2 {
			break
		}
		used += cost
		keep = i + 1
	}
	recent = recent[:keep]

	// 最近几条答复引用过的资料带到本轮。
	loc, _ := s.inventory.Location(inventory.Scope{ProjectID: conv.ProjectID, Environment: conv.Environment})
	carried := carryEvidence(recent, recorder, loc)

	// 之前带了附件的提问，后面注明附件编号（内容不重复发，需要时模型用 read_attachment 读）。
	attached, err := s.attachmentsByMessage(ctx, conv.ID)
	if err != nil {
		return "", nil, err
	}
	history := make([]*schema.Message, 0, len(recent))
	for i := len(recent) - 1; i >= 0; i-- { // 倒序取出，再按时间顺序放回
		switch recent[i].Role {
		case RoleUser:
			content := recent[i].Content
			if recent[i].Interjection {
				content = interjectionHistory(content)
			}
			if list := attached[recent[i].ID]; len(list) > 0 {
				names := make([]string, 0, len(list))
				for _, att := range list {
					names = append(names, fmt.Sprintf("A%d %s", att.ID, att.Name))
				}
				content += prompts.Render("chat/history-attachments.tmpl", map[string][]string{"Names": names})
			}
			history = append(history, schema.UserMessage(content))
		case RoleAssistant:
			// 以前答复里的 [E编号] 只在当轮有效：带到本轮的资料换成本轮的编号，其余去掉（留着模型会照抄，来源里就成了“编号不存在”）。
			content := stripEvidenceRefs(recent[i].Content)
			if refs, ok := carried.Refs[recent[i].ID]; ok {
				content = remapEvidenceRefs(recent[i].Content, refs)
			}
			// 个人记忆的 [M编号] 也不带过去：这一轮用到时按提示词里的小索引重新标（记忆可能已经删了、改了）
			history = append(history, schema.AssistantMessage(stripMemoryRefs(content), nil))
		}
	}
	// 历史必须以用户消息开头，否则部分模型会报错。
	for len(history) > 0 && history[0].Role != schema.User {
		history = history[1:]
	}
	return memoryPrompt(conv.MemorySummary) + carried.Prompt, history, nil
}

// memoryPrompt 是系统提示词里“较早内容的摘要”那一段（prompts/chat/memory-summary.tmpl）。
func memoryPrompt(summary string) string {
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return ""
	}
	return prompts.Render("chat/memory-summary.tmpl", map[string]string{"Summary": summary})
}

// scheduleFold 回答结束后在后台检查要不要压缩记忆。同一个会话同时只跑一个。
func (s *Service) scheduleFold(conversationID uint) {
	s.foldMu.Lock()
	if s.folding[conversationID] {
		s.foldMu.Unlock()
		return
	}
	s.folding[conversationID] = true
	s.foldMu.Unlock()

	s.turns.wg.Add(1)
	background.Go(s.baseContext(), "压缩记忆", func() {
		defer s.turns.wg.Done()
		defer func() {
			s.foldMu.Lock()
			delete(s.folding, conversationID)
			s.foldMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(s.baseContext(), 3*time.Minute)
		defer cancel()
		if err := s.foldMemory(ctx, conversationID); err != nil && ctx.Err() == nil {
			log.Printf("警告：会话 #%d 压缩记忆失败（不影响回答，下次回答后再试）：%v", conversationID, err)
		}
	})
}

// recentShare 是知道模型上下文长度时，最近原话最多占上下文的比例。
const recentShare = 0.2

// recentBudget 是这个模型每次提问带的最近原话预算：配置的 recent_tokens，本地模型上下文短时不超过上下文长度的 20%。
func (s *Service) recentBudget(choice agent.ModelChoice) int {
	return choice.BudgetFor(s.memory.RecentTokens, recentShare)
}

// toolResultTokens 是本轮工具结果累计多少 token 以后开始压缩较早的结果（agent/compact.go）。
// 从头到尾没人看着的回答（任务、故障自动调查）用更小的门槛：它们有 token 上限，
// 旧结果每调用一次模型都要重发，早点压缩能在同样的额度里多查几步。
// tool_result_tokens 设成 0（关掉压缩）时这里也不压缩；无人值守的门槛只会更小，不会更大。
func (s *Service) toolResultTokens(unattended bool) int {
	configured := s.opts.ToolResultTokens
	if !unattended || configured <= 0 || s.opts.UnattendedToolResultTokens <= 0 {
		return configured
	}
	return min(configured, s.opts.UnattendedToolResultTokens)
}

// foldMemory 未压缩的消息超过预算时，把较早的几条并进摘要。
func (s *Service) foldMemory(ctx context.Context, conversationID uint) error {
	conv, err := s.getConversation(ctx, conversationID)
	if err != nil {
		return err
	}
	var pending []Message
	if err := s.db.WithContext(ctx).
		Where("conversation_id = ? AND id > ? AND content <> ''", conv.ID, conv.MemoryUntil).
		Order("id").Limit(1000).Find(&pending).Error; err != nil {
		return err
	}
	// 和提问时带最近原话用同一个预算（本地模型上下文短时会缩小，见 recentBudget），超出的部分才并进摘要。
	choice := s.runner.Pick(modelIDOf(conv))
	fold := pickFold(pending, s.recentBudget(choice))
	if len(fold) == 0 {
		return nil
	}
	if choice.Model == nil {
		return errors.New("没有可用的模型")
	}

	release, _, err := s.gate.acquire(ctx, nil)
	if err != nil {
		return err
	}
	defer release()
	loc := s.locationOf(conv)
	input := []*schema.Message{
		schema.SystemMessage(foldSystemPrompt),
		schema.UserMessage(foldPrompt(conv.MemorySummary, fold, s.memory.SummaryChars, loc)),
	}
	out, err := s.runner.Generate(ctx, choice.Model, input)
	if err != nil {
		return fmt.Errorf("调用模型生成摘要失败: %w", err)
	}
	var spent agent.Usage
	spent.Add(out)
	s.recordUsage(context.WithoutCancel(ctx), conv, choice, spent, usageKindMemory)

	summary := strings.TrimSpace(out.Content)
	if summary == "" {
		return errors.New("模型返回了空摘要")
	}
	// 模型不一定守字数：超过要求的 1.5 倍就截断，免得摘要越滚越长。
	if limit := s.memory.SummaryChars * 3 / 2; utf8.RuneCountInString(summary) > limit {
		summary = string([]rune(summary)[:limit]) + "…"
	}

	// 带条件更新：期间别的地方已经更新过摘要（例如另一个实例），就放弃这次结果。
	last := fold[len(fold)-1].ID
	res := s.db.WithContext(ctx).Model(&Conversation{}).
		Where("id = ? AND memory_until = ?", conv.ID, conv.MemoryUntil).
		UpdateColumns(map[string]any{
			"memory_summary": summary, "memory_until": last,
			"memory_folded": conv.MemoryFolded + len(fold), "memory_updated_at": time.Now(),
		})
	if res.Error != nil {
		return fmt.Errorf("保存摘要失败: %w", res.Error)
	}
	if res.RowsAffected > 0 {
		log.Printf("会话 #%d：把 %d 条较早的消息压缩进摘要（摘要 %d 字）", conv.ID, len(fold), utf8.RuneCountInString(summary))
		before := agent.EstimateTokens(conv.MemorySummary)
		for _, m := range fold {
			before += agent.EstimateTokens(m.Content)
		}
		s.recordFold(ctx, MemoryFold{ConversationID: conv.ID, UntilMessageID: last, Folded: len(fold),
			TokensBefore: before, TokensAfter: agent.EstimateTokens(summary), Summary: summary})
	}
	return nil
}

// pickFold 决定把哪些消息并进摘要：未压缩的消息总量没超过预算时不压缩；
// 超过时从最早的开始挑，直到剩下的不超过预算的 6 成。切分点放在一条用户消息之前（剩下的从提问开始），
// 并且至少留下最近一问一答。
func pickFold(pending []Message, budget int) []Message {
	total := 0
	costs := make([]int, len(pending))
	for i, m := range pending {
		costs[i] = agent.EstimateTokens(m.Content)
		total += costs[i]
	}
	if total <= budget || len(pending) <= 2 {
		return nil
	}
	target := budget * 6 / 10
	cut, remaining := 0, total
	for cut < len(pending)-2 && remaining > target {
		remaining -= costs[cut]
		cut++
	}
	// 让剩下的部分从用户的提问开始。
	for cut < len(pending)-2 && pending[cut].Role != RoleUser {
		cut++
	}
	if cut == 0 {
		return nil
	}
	return pending[:cut]
}

// foldSystemPrompt 是生成摘要时的系统提示词。
var foldSystemPrompt = prompts.Text("chat/memory-fold-system.md")

// foldPrompt 是生成摘要的提示词（prompts/chat/memory-fold.tmpl）：旧摘要 + 这次要并进去的消息。
func foldPrompt(previous string, fold []Message, maxChars int, loc *time.Location) string {
	type message struct{ When, Who, Content string }
	data := struct {
		MaxChars int
		Previous string
		Messages []message
	}{MaxChars: maxChars, Previous: strings.TrimSpace(previous)}
	for _, m := range fold {
		who := "助手"
		if m.Role == RoleUser {
			who = "用户"
			if m.AskedBy != "" {
				who += " " + m.AskedBy
			}
		}
		data.Messages = append(data.Messages, message{When: m.CreatedAt.In(loc).Format("01-02 15:04"), Who: who,
			Content: clipMiddle(stripEvidenceRefs(m.Content), foldMessageChars)})
	}
	return prompts.Render("chat/memory-fold.tmpl", data)
}

// clipMiddle 太长的文字只留开头和结尾（结论常在开头，建议常在结尾）。
func clipMiddle(text string, maxRunes int) string {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	head := maxRunes * 2 / 3
	tail := maxRunes - head
	return string(runes[:head]) + "\n…（中间省略）…\n" + string(runes[len(runes)-tail:])
}

// locationOf 返回会话所在环境的时区（摘要里写时间用），找不到时用服务器时区。
func (s *Service) locationOf(conv *Conversation) *time.Location {
	env, err := s.inventory.Environment(inventory.Scope{ProjectID: conv.ProjectID, Environment: conv.Environment})
	if err == nil && env.Timezone != "" {
		if loc, err := time.LoadLocation(env.Timezone); err == nil {
			return loc
		}
	}
	return time.Local
}

// usageKindMemory 是记忆摘要在用量表里的类型（和 chat、incident 并列）。
const usageKindMemory = "memory"
