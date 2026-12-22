package chat

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// 本文件把多 Agent 编排和人机协作（agent 包的 collab.go、desk.go、restart.go、resume.go）接进对话服务：
//
//   - 设定 › 并发与重试 里的“允许派子 Agent”“同时最多几个子 Agent”“查得多时，写答复前先交复核员”（runsettings 推过来）；
//   - 回答途中人还能说话：插话（Interject）、回答询问卡片（AnswerCard）、点进子 Agent 直接对它说（TellAgent）；
//   - 每次回答的运行记录（run_traces）：答完存下来，右侧“协作”面板点开看；保留 30 天；
//   - 到上限停下的阶段性答复存了进度，点“接着查”（AskOptions.Continue）从进度接着走、不重查。

// TeamSettings 是多 Agent 的全局设置（设定 › 并发与重试）。零值表示关着（测试、没接 runsettings 时）。
type TeamSettings struct {
	Enabled    bool
	MaxRunning int // 同时最多几个子 Agent，0 表示默认（agent.DefaultMaxRunning）
	Review     bool
}

// teamSettings 存现在生效的设置。
type teamSettings struct {
	mu  sync.RWMutex
	cur TeamSettings
}

// SetTeamSettings 改多 Agent 的设置（runsettings 保存后调用），下一轮回答生效。
func (s *Service) SetTeamSettings(v TeamSettings) {
	s.team.mu.Lock()
	s.team.cur = v
	s.team.mu.Unlock()
}

func (s *Service) teamSettings() TeamSettings {
	s.team.mu.RLock()
	defer s.team.mu.RUnlock()
	return s.team.cur
}

// RunTrace 是一次回答的运行记录（run_traces 表）。
type RunTrace struct {
	MessageID      uint                  `gorm:"primaryKey" json:"message_id"`
	ConversationID uint                  `json:"conversation_id"`
	Nodes          []agent.TraceNode     `gorm:"serializer:json;type:jsonb" json:"nodes"`
	Agents         []agent.AgentSnapshot `gorm:"serializer:json;type:jsonb" json:"agents,omitempty"`
	Checkpoint     *checkpointRow        `gorm:"serializer:json;type:jsonb" json:"-"`
	CreatedAt      time.Time             `json:"created_at"`
}

func (RunTrace) TableName() string { return "run_traces" }

// checkpointRow 是存下来的进度：agent.Checkpoint 加上当时的全部证据（续查时按原来的顺序放回证据登记，编号就和上次一样）。
type checkpointRow struct {
	agent.Checkpoint
	Evidence []evidence.Evidence `json:"evidence"`
}

// traceRetention 是运行记录保留多久。
const traceRetention = 30 * 24 * time.Hour

// 回答途中说话的错误。
var (
	// ErrNoLive 表示这个会话没有能插话的回答（没在回答，或者是没人看着的自动调查）。
	ErrNoLive = errors.New("现在没有进行中的回答可以插话")
	// ErrLiveForbidden 表示不是这个问题的提问人：回答途中插话、回答卡片、对子 Agent 说话和“停止”一样，
	// 只有提问人（自动调查发起的，能停止系统回答的人）能做，别人只能看。
	ErrLiveForbidden = errors.New("只有提出这个问题的人能在回答途中插话、回答询问卡片或对子 Agent 说话")
	// ErrTooLong 表示回答途中说的话太长。
	ErrTooLong = fmt.Errorf("回答途中说的话最多 %d 字，长的内容请等答完再问", maxLiveRunes)
	// ErrTeamOff 表示设定里关了“允许派子 Agent”，不能对子 Agent 说话。
	ErrTeamOff = errors.New("设定里关了“允许派子 Agent”，不能重启子 Agent")
)

// maxLiveRunes 是回答途中一句话（插话、卡片里打的字、对子 Agent 说的）的字数上限：
// 这些话会原样进主管和子 Agent 的上下文，太长会挤掉额度。
const maxLiveRunes = 4000

// checkLiveText 去掉首尾空白并检查长度。
func checkLiveText(text string) (string, error) {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > maxLiveRunes {
		return "", ErrTooLong
	}
	return text, nil
}

// liveFor 返回会话里本实例上进行中、能插话的回答。只有这个问题的提问人能拿到（规则和“停止”一样）。
func (s *Service) liveFor(ctx context.Context, a Actor, conversationID uint) (*Conversation, *liveTurn, error) {
	conv, err := s.conversationFor(ctx, a, conversationID)
	if err != nil {
		return nil, nil, err
	}
	t := s.turns.local(conversationID)
	if t == nil {
		if state, _ := s.turns.state(ctx, conversationID); state != nil {
			return nil, nil, ErrTurnElsewhere
		}
		return nil, nil, ErrNoLive
	}
	if t.live == nil {
		return nil, nil, ErrNoLive
	}
	if !a.canStop(t.askedByID) {
		return nil, nil, ErrLiveForbidden
	}
	return conv, t, nil
}

// Interject 是回答途中又说的一句（补充、改口、“先不查这个”）。有卡片在等回答时，这句话也算对最早那张卡片的回答。
// 存成一条用户消息（interjection），推给正在看的页面，主管下一步之前收到。
func (s *Service) Interject(ctx context.Context, a Actor, conversationID uint, text string) (*Message, error) {
	text, err := checkLiveText(text)
	if err != nil {
		return nil, err
	}
	if text == "" {
		return nil, errors.New("要说的话不能为空")
	}
	conv, t, err := s.liveFor(ctx, a, conversationID)
	if err != nil {
		return nil, err
	}
	by, _ := a.askedBy()
	cardID := t.live.Interject(text, by)
	return s.saveInterjection(ctx, conv, t, a, text, cardID)
}

// AnswerCard 回答询问卡片：点了第 option 个选项（从 0 起），或者打字（option < 0，text 是打的字）。
func (s *Service) AnswerCard(ctx context.Context, a Actor, conversationID uint, cardID string, option int, text string) (*Message, error) {
	text, err := checkLiveText(text)
	if err != nil {
		return nil, err
	}
	conv, t, err := s.liveFor(ctx, a, conversationID)
	if err != nil {
		return nil, err
	}
	by, _ := a.askedBy()
	answer, err := t.live.AnswerCard(cardID, option, text, by)
	if err != nil {
		return nil, err
	}
	question := cardID
	for _, c := range t.live.Cards() {
		if c.ID == cardID {
			question = c.Question
		}
	}
	// 引的问题里不带证据编号：答完来源重新编号，之后的对话里它也指不到原来那条
	return s.saveInterjection(ctx, conv, t, a, fmt.Sprintf("（回答「%s」）%s", stripEvidenceRefs(question), answer), cardID)
}

// saveInterjection 把回答途中说的话存成一条用户消息，并推给正在看的页面。
func (s *Service) saveInterjection(ctx context.Context, conv *Conversation, t *liveTurn, a Actor, text, cardID string) (*Message, error) {
	askedBy, askedByID := a.askedBy()
	msg := &Message{ConversationID: conv.ID, Role: RoleUser, Content: text, AskedBy: askedBy, AskedByID: askedByID, Interjection: true}
	if err := s.db.WithContext(ctx).Create(msg).Error; err != nil {
		return nil, fmt.Errorf("保存插话失败: %w", err)
	}
	t.publish(event.Event{Type: event.TypeInterjection, Data: event.Interjection{
		MessageID: msg.ID, Content: text, AskedBy: askedBy, CardID: cardID}})
	return msg, nil
}

// priorRef 认“之前问题里的子 Agent”的引用，例如 m42/A1。
var priorRef = regexp.MustCompile(`^m(\d+)/(A\d+)$`)

// TellAgent 是用户点进一个子 Agent 直接对它说话。agentRef 是本轮的编号（A1），或者之前问题里的引用（m42/A1）。
//
//   - 回答还在跑：说的是本轮的子 Agent，它还在跑就送进它的收件箱，交了报告就按这一轮的进度重启它；
//   - 没在回答：说的是之前问题里的子 Agent，开一轮新的回答，一开始就按上次的进度重启它，主管等它的新报告给更新后的答复。
//
// 返回给页面看的说明；开了新的一轮时返回 started=true（页面接着订阅进度）。
func (s *Service) TellAgent(ctx context.Context, a Actor, conversationID uint, agentRef, text string) (note string, started bool, err error) {
	text, err = checkLiveText(text)
	if err != nil {
		return "", false, err
	}
	agentRef = strings.TrimSpace(agentRef)
	if text == "" || agentRef == "" {
		return "", false, errors.New("要写对哪个子 Agent 说什么")
	}
	if _, t, err := s.liveFor(ctx, a, conversationID); err == nil {
		by, _ := a.askedBy()
		if m := priorRef.FindStringSubmatch(agentRef); m != nil {
			// 回答还在跑，又想重启之前问题里的子 Agent：当插话交给主管（主管手上有 restart_agent）
			msg := fmt.Sprintf("（对之前的子 Agent %s 说）%s", agentRef, text)
			if _, err := s.Interject(ctx, a, conversationID, msg); err != nil {
				return "", false, err
			}
			return "已经转给主管，由它决定重启", false, nil
		}
		note, err := t.live.TellAgent(agentRef, text, by)
		return note, false, err
	} else if !errors.Is(err, ErrNoLive) {
		return "", false, err
	}
	if !s.teamSettings().Enabled {
		return "", false, ErrTeamOff
	}
	if !priorRef.MatchString(agentRef) {
		return "", false, fmt.Errorf("子 Agent 的引用不对：%s", agentRef)
	}
	// 先确认这个子 Agent 还在（置顶的一直在，别的跟着运行记录保留 30 天），不在就不开新的一轮、不花 token
	if _, err := s.priorAgent(ctx, conversationID, agentRef); err != nil {
		return "", false, err
	}
	_, err = s.startTurn(ctx, a, conversationID, text, AskOptions{RestartAgent: agentRef}, nil)
	if err != nil {
		return "", false, err
	}
	return "已经按上次的进度重启，主管会给更新后的答复", true, nil
}

// questionBefore 返回一条答复对应的问题（它前面最近的一条不是插话的用户消息）。
func (s *Service) questionBefore(ctx context.Context, conversationID, replyID uint) string {
	var q Message
	err := s.db.WithContext(ctx).Select("content").
		Where("conversation_id = ? AND id < ? AND role = ? AND interjection = false", conversationID, replyID, RoleUser).
		Order("id DESC").Limit(1).Take(&q).Error
	if err != nil {
		return ""
	}
	return q.Content
}

// loadCheckpoint 读这个会话最近一条答复存的进度（点“接着查”时）。最近一条不是到上限停下的、或者记录已过期时返回错误。
func (s *Service) loadCheckpoint(ctx context.Context, conversationID uint) (*checkpointRow, error) {
	var last Message
	err := s.db.WithContext(ctx).Select("id", "resumable").
		Where("conversation_id = ? AND role = ?", conversationID, RoleAssistant).Order("id DESC").Limit(1).Take(&last).Error
	if err != nil || !last.Resumable {
		return nil, errors.New("最近一条答复不是到上限停下的，不能接着查")
	}
	var row RunTrace
	if err := s.db.WithContext(ctx).Select("checkpoint").Where("message_id = ?", last.ID).Take(&row).Error; err != nil ||
		row.Checkpoint == nil {
		return nil, errors.New("上次的进度已经过了保留期（30 天），请重新提问")
	}
	return row.Checkpoint, nil
}

// seedCheckpointEvidence 把上次的证据按原来的顺序放回本轮的证据登记：编号和上次一样，上次的结果里写的 [E3] 还是同一条。
func seedCheckpointEvidence(recorder *evidence.Recorder, cp *checkpointRow) {
	for _, item := range cp.Evidence {
		item.ID = ""
		recorder.Add(item)
	}
}

// saveTrace 答完存运行记录：证据编号换成答复里的（renumbered；报告、消息这些文字用 recite 换），记下哪些被引用了；子 Agent 的样子也一起存。
// 进度（checkpoint）里的编号不换：续查时按 items 原来的顺序放回证据登记，编号就和上次查的时候一样。
// 返回存下的这一条；没有任何节点（极少见：排队时就停了）、没存成时返回 nil。
func (s *Service) saveTrace(ctx context.Context, conv *Conversation, reply *Message, trace *agent.Trace, result *agent.TurnResult,
	items []evidence.Evidence, renumbered map[string]string, recite func(string) string) *RunTrace {
	if trace == nil || reply.ID == 0 {
		return nil
	}
	cited := map[string]bool{}
	if reply.Sources != nil {
		for _, id := range reply.Sources.Cited {
			cited[id] = true
		}
	}
	row := &RunTrace{MessageID: reply.ID, ConversationID: conv.ID, Nodes: trace.Finish(renumbered, cited, recite)}
	if len(row.Nodes) == 0 {
		return nil
	}
	if result != nil {
		for _, snap := range result.Agents {
			row.Agents = append(row.Agents, snap.Recited(recite))
		}
		if result.Checkpoint != nil {
			row.Checkpoint = &checkpointRow{Checkpoint: *result.Checkpoint, Evidence: items}
		}
	}
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(row).Error
	if err != nil {
		log.Printf("会话 #%d：保存运行记录失败（不影响答复）：%v", conv.ID, err)
		return nil
	}
	if row.Checkpoint != nil {
		s.db.WithContext(ctx).Model(&Message{}).Where("id = ?", reply.ID).Update("resumable", true)
		reply.Resumable = true
	}
	return row
}

// Trace 返回一条答复的运行记录（右侧“协作”面板用）。子 Agent 用过的查法不返回：是留给重启用的，节点里也都有。
// 没有记录（开关关着时也有：单 Agent 的调用和工具）或已过期时返回 ErrNotFound。
func (s *Service) Trace(ctx context.Context, a Actor, conversationID, messageID uint) (*RunTrace, error) {
	if _, err := s.conversationFor(ctx, a, conversationID); err != nil {
		return nil, err
	}
	var row RunTrace
	err := s.db.WithContext(ctx).Select("message_id", "conversation_id", "nodes", "agents", "created_at").
		Where("message_id = ? AND conversation_id = ?", messageID, conversationID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("读取运行记录失败: %w", err)
	}
	for i := range row.Agents {
		row.Agents[i].Queries = nil
	}
	return &row, nil
}

// cleanTraces 删掉过了保留期的运行记录（每天一次，跟着附件清理一起跑）。
func (s *Service) cleanTraces(ctx context.Context) {
	res := s.db.WithContext(ctx).Where("created_at < ?", time.Now().Add(-traceRetention)).Delete(&RunTrace{})
	if res.Error != nil && ctx.Err() == nil {
		log.Printf("清理过期的运行记录失败：%v", res.Error)
		return
	}
	if res.RowsAffected > 0 {
		// 进度跟着记录一起没了：那些答复不再显示“接着查”
		s.db.WithContext(ctx).Exec(`UPDATE messages SET resumable = false
			WHERE resumable AND NOT EXISTS (SELECT 1 FROM run_traces r WHERE r.message_id = messages.id)`)
		log.Printf("清理了 %d 条过期的运行记录", res.RowsAffected)
	}
}

// teamOptions 是这一轮的多 Agent 设置：设定里的开关和上限，加上重启要用的之前的子 Agent。
func (s *Service) teamOptions(ctx context.Context, conv *Conversation, question *Message, restartRef string, by string) agent.TeamOptions {
	ts := s.teamSettings()
	opts := agent.TeamOptions{Enabled: ts.Enabled, MaxRunning: ts.MaxRunning, Review: ts.Review}
	if !ts.Enabled {
		return opts
	}
	opts.PriorAgents = s.priorAgents(ctx, conv.ID, question.ID)
	if restartRef != "" {
		// 点的可能是更早的（名册里往回列 30 次，提示词里只列最近几次）：补进来才重启得了
		if !slices.ContainsFunc(opts.PriorAgents, func(p agent.PriorAgent) bool { return p.Ref == restartRef }) {
			if p, err := s.priorAgent(ctx, conv.ID, restartRef); err == nil {
				opts.PriorAgents = append(opts.PriorAgents, *p)
			}
		}
		opts.RestartNow = &agent.RestartRequest{Ref: restartRef, Text: question.Content, By: by}
	}
	return opts
}

// pauseSlot 让“卡片没人回答、整轮停下来等人”时先让出全局并发名额，等到回答再领回来（agent.Live.Pause）。
type pauseSlot struct {
	mu      sync.Mutex
	release func()
}

func (p *pauseSlot) releaseNow() {
	p.mu.Lock()
	r := p.release
	p.release = nil
	p.mu.Unlock()
	if r != nil {
		r()
	}
}

func (p *pauseSlot) set(r func()) {
	p.mu.Lock()
	p.release = r
	p.mu.Unlock()
}

// 同时停着等询问卡片的回答最多几个：每个人、整个服务。等卡片时让出了全局并发名额，所以要另外限制，
// 免得有人开很多回答都停着等卡片，占着内存（每个最多停 24 小时）。到了上限主管就发不出新卡片，按已有的信息接着答。
const (
	maxCardTurnsPerUser = 3
	maxCardTurnsTotal   = 20
)

// allowCard 返回接给 Live.AllowCard 的函数：数本实例上有卡片在等回答的回答，到上限就不让发新卡片。
// 先数、后登记卡片，两个回答同一瞬间发卡片时可能多放过一个；只数本实例。并发回答受全局名额限制，多不了几个，接受这个误差。
func (s *Service) allowCard(askedByID *uint) func() error {
	return func() error {
		mine, total := s.turns.cardWaiting(askedByID)
		if askedByID != nil && mine >= maxCardTurnsPerUser {
			return fmt.Errorf("提问人已经有 %d 个回答在等询问卡片的回答，不能再发卡片：按已有的信息接着做，拿不准的写进答复的“需要人确认”", mine)
		}
		if total >= maxCardTurnsTotal {
			return fmt.Errorf("服务上已经有 %d 个回答在等询问卡片的回答，不能再发卡片：按已有的信息接着做，拿不准的写进答复的“需要人确认”", total)
		}
		return nil
	}
}

// livePause 返回接给 Live.Pause 的函数：让出名额，提醒不在页面上的提问人有卡片在等他（asking）；
// 返回的函数重新排队领名额（排队时推送位置）。
func (s *Service) livePause(ctx context.Context, slot *pauseSlot, publish event.Sink, asking func()) func() func() {
	return func() func() {
		slot.releaseNow()
		asking()
		return func() {
			r, queued, err := s.gate.acquire(ctx, func(pos int) {
				publish(event.Event{Type: event.TypeQueued, Data: event.Queued{Position: pos}})
			})
			if err != nil {
				return
			}
			slot.set(r)
			if queued { // 轮到了：页面收起“排队中”
				publish(event.Event{Type: event.TypeQueued, Data: event.Queued{Position: 0}})
			}
		}
	}
}

// interjectionHistory 是插话在之后几轮的历史里的样子：注明是回答途中补充的。
func interjectionHistory(content string) string { return "（回答途中补充）" + content }
