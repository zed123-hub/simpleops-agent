package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
)

// 本文件是会话的子 Agent 名册和置顶（docs/design/33 第 5 节）。
//
// 一个会话一个主管，之前的问题里派过的子 Agent 都列在右侧“协作”面板：已解决的、置顶的、没查完的（正在查的由进度推送带过去）。
// 用户觉得好用的可以置顶（一个会话最多 maxPins 个，只在这个会话里用）：
//
//   - 置顶的另存一份它答完时的样子（agent_pins），运行记录过了 30 天保留期也还在，照样能看、能让它接着干；
//   - 主管派活时，原来的活对得上的优先让置顶的干（prompts/agent/team.tmpl）；
//   - 置顶的被重启、交了新报告，置顶跟着换成新的那次；这次没查完就不换。
//
// 能在这个会话里提问的人都能看名册、置顶。

const (
	// maxPins 是一个会话里最多置顶几个：置顶的每个都要写进主管的提示词，太多占额度，主管也挑不过来。
	maxPins = 10
	// rosterAnswers 是名册往回看几次派过子 Agent 的回答；priorAnswers 是主管能重启最近几次回答里的（置顶的不受它限制）。
	rosterAnswers = 30
	priorAnswers  = 6
	// rosterReportRunes、rosterQuestionRunes 是名册里没置顶的报告、问题各留多少字（点开看全文走运行记录）。
	rosterReportRunes   = 200
	rosterQuestionRunes = 200
)

// 置顶的错误。
var (
	// ErrTooManyPins 表示这个会话置顶的已经满了。
	ErrTooManyPins = fmt.Errorf("一个会话最多置顶 %d 个子 Agent，先取消一个再置顶", maxPins)
	// ErrPinClosed 表示点置顶时这一轮刚好答完：名册已经换成之前问题里的引用，重新点一次就行。
	ErrPinClosed = errors.New("这一轮刚答完，请再点一次置顶")
)

// AgentPin 是 agent_pins 表的一行：会话里置顶的一个子 Agent。
type AgentPin struct {
	ID             uint `gorm:"primaryKey"`
	ConversationID uint
	MessageID      uint                // 它是哪条答复里的
	AgentID        string              // 那条答复里的编号（A1）
	Question       string              // 那条答复对应的问题
	Snapshot       agent.AgentSnapshot `gorm:"serializer:json;type:jsonb"`
	AnsweredAt     time.Time           // 它交报告的时间
	PinnedBy       string
	CreatedAt      time.Time
}

// TableName 指定表名。
func (AgentPin) TableName() string { return "agent_pins" }

func (p *AgentPin) ref() string { return agent.PriorRef(p.MessageID, p.AgentID) }

// RosterAgent 是名册里的一个子 Agent。
type RosterAgent struct {
	Ref        string    `json:"ref"` // 例如 m42/A1：置顶、让它接着干时用
	MessageID  uint      `json:"message_id"`
	AgentID    string    `json:"agent_id"`
	Title      string    `json:"title"`
	Status     string    `json:"status"` // done / error / stopped
	Question   string    `json:"question,omitempty"`
	Report     string    `json:"report,omitempty"` // 没置顶的只有开头一段
	Error      string    `json:"error,omitempty"`
	Steps      int       `json:"steps,omitempty"`
	Tokens     int       `json:"tokens,omitempty"`
	RestartOf  string    `json:"restart_of,omitempty"` // 它是重启的哪一个（写成 m42/A1）
	AnsweredAt time.Time `json:"answered_at"`
	Pinned     bool      `json:"pinned,omitempty"`
	PinnedBy   string    `json:"pinned_by,omitempty"`
	Brief      string    `json:"brief,omitempty"` // 派给它的活，置顶的才带（运行记录过期以后页面靠它显示）
}

// Roster 是会话的子 Agent 名册：置顶的在前，其余最近的在前。
type Roster struct {
	Agents []RosterAgent `json:"agents"`
	// LivePins 是正在回答的这一轮里已经点了置顶的（A1、A2……），答完存下来。
	LivePins []string `json:"live_pins"`
	MaxPins  int      `json:"max_pins"`
}

// Roster 返回会话的子 Agent 名册。
func (s *Service) Roster(ctx context.Context, a Actor, conversationID uint) (*Roster, error) {
	conv, err := s.conversationFor(ctx, a, conversationID)
	if err != nil {
		return nil, err
	}
	pins, err := s.pins(ctx, conv.ID)
	if err != nil {
		return nil, err
	}
	answers, err := s.agentAnswers(ctx, conv.ID, rosterAnswers)
	if err != nil {
		return nil, err
	}
	out := &Roster{Agents: []RosterAgent{}, LivePins: []string{}, MaxPins: maxPins}
	seen := map[string]bool{}
	for i := range pins {
		p := &pins[i]
		seen[p.ref()] = true
		entry := rosterAgent(p.MessageID, p.Snapshot, p.Question, p.AnsweredAt)
		entry.Pinned, entry.PinnedBy, entry.Brief = true, p.PinnedBy, p.Snapshot.Brief
		out.Agents = append(out.Agents, entry)
	}
	replaced := replacedAgents(answers)
	for _, answer := range answers {
		for i := len(answer.Agents) - 1; i >= 0; i-- {
			ref := agent.PriorRef(answer.MessageID, answer.Agents[i].ID)
			if seen[ref] || replaced[ref] {
				continue
			}
			entry := rosterAgent(answer.MessageID, answer.Agents[i], answer.Question, answer.CreatedAt)
			entry.Report = cutRunes(entry.Report, rosterReportRunes)
			out.Agents = append(out.Agents, entry)
		}
	}
	if t := s.turns.local(conv.ID); t != nil {
		out.LivePins = t.pinned()
	}
	return out, nil
}

func rosterAgent(messageID uint, snap agent.AgentSnapshot, question string, at time.Time) RosterAgent {
	return RosterAgent{Ref: agent.PriorRef(messageID, snap.ID), MessageID: messageID, AgentID: snap.ID, Title: snap.Title,
		Status: snap.Status, Question: cutRunes(headline(question), rosterQuestionRunes), Report: snap.Report, Error: snap.Error,
		Steps: snap.Steps, Tokens: snap.Tokens, RestartOf: fullRef(messageID, snap.RestartOf), AnsweredAt: at}
}

// headline 是名册里显示的问题：多行的只留第一行（自动调查、任务的问题后面跟着一长串要求）；第一行只有几个字（“你好：”）时照原样。
func headline(question string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(question), "\n")
	if first = strings.TrimSpace(first); utf8.RuneCountInString(first) < 10 {
		return question
	}
	return first
}

// fullRef 把“重启的哪一个”写成会话里通用的引用：同一轮里重启的只写了编号（A1），补上是哪条答复里的。
func fullRef(messageID uint, ref string) string {
	if liveRef.MatchString(ref) {
		return agent.PriorRef(messageID, ref)
	}
	return ref
}

// answerAgents 是一条答复派过的子 Agent。
type answerAgents struct {
	MessageID uint
	CreatedAt time.Time
	Question  string
	Agents    []agent.AgentSnapshot
}

// agentAnswers 读会话里最近 limit 条派过子 Agent 的答复，最近的在前。用过的查法（records）名册用不到，在数据库里就去掉：
// rc.19 以前存的还带着查过的原始结果，一条可能有几百 KB。
func (s *Service) agentAnswers(ctx context.Context, conversationID uint, limit int) ([]answerAgents, error) {
	var rows []struct {
		MessageID uint
		CreatedAt time.Time
		Question  string
		Agents    string
	}
	err := s.db.WithContext(ctx).Raw(`
		SELECT r.message_id, r.created_at, COALESCE(q.content, '') AS question,
		       (SELECT jsonb_agg(x.a - 'records' ORDER BY x.n) FROM jsonb_array_elements(r.agents) WITH ORDINALITY AS x(a, n)) AS agents
		FROM run_traces r
		LEFT JOIN LATERAL (
			SELECT m.content FROM messages m
			WHERE m.conversation_id = r.conversation_id AND m.id < r.message_id AND m.role = ? AND NOT m.interjection
			ORDER BY m.id DESC LIMIT 1) q ON true
		WHERE r.conversation_id = ?
		  AND CASE WHEN jsonb_typeof(r.agents) = 'array' THEN jsonb_array_length(r.agents) ELSE 0 END > 0
		ORDER BY r.message_id DESC LIMIT ?`, RoleUser, conversationID, limit).Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取子 Agent 名册失败: %w", err)
	}
	out := make([]answerAgents, 0, len(rows))
	for _, row := range rows {
		answer := answerAgents{MessageID: row.MessageID, CreatedAt: row.CreatedAt, Question: row.Question}
		if err := json.Unmarshal([]byte(row.Agents), &answer.Agents); err != nil {
			return nil, fmt.Errorf("读取子 Agent 名册失败: %w", err)
		}
		out = append(out, answer)
	}
	return out, nil
}

// replacedAgents 找出已经有更新一次的：它被重启过，重启的那个（或者再往后重启的）查完交了报告。
// 这些不再单独列，同一个子 Agent 只出现一次；重启的没查完时，原来那次照样列着。answers 最近的在前。
func replacedAgents(answers []answerAgents) map[string]bool {
	from := map[string]string{} // 引用 → 它是重启的哪一个
	replaced := map[string]bool{}
	for i := len(answers) - 1; i >= 0; i-- { // 从旧到新：重启的一定比原来那个晚
		answer := answers[i]
		for _, snap := range answer.Agents {
			ref := agent.PriorRef(answer.MessageID, snap.ID)
			from[ref] = fullRef(answer.MessageID, snap.RestartOf)
			if !snap.Solved() {
				continue
			}
			for old := from[ref]; old != ""; old = from[old] {
				replaced[old] = true
			}
		}
	}
	return replaced
}

// cutRunes 把 text 截到 n 个字，截断时加省略号。
func cutRunes(text string, n int) string {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	return string([]rune(text)[:n]) + "…"
}

// ---------- 置顶 ----------

// liveRef 认这一轮的子 Agent 编号（A1）。
var liveRef = regexp.MustCompile(`^A\d+$`)

// pins 读会话里置顶的子 Agent，后置顶的在前。
func (s *Service) pins(ctx context.Context, conversationID uint) ([]AgentPin, error) {
	var out []AgentPin
	if err := s.db.WithContext(ctx).Where("conversation_id = ?", conversationID).Order("id DESC").Find(&out).Error; err != nil {
		return nil, fmt.Errorf("读取置顶的子 Agent 失败: %w", err)
	}
	return out, nil
}

// PinAgent 置顶（pinned 为 true）或取消置顶会话里的一个子 Agent，返回改完的名册。
// ref 是之前问题里的引用（m42/A1），或者正在回答的这一轮的编号（A1，答完再存下来）。
func (s *Service) PinAgent(ctx context.Context, a Actor, conversationID uint, ref string, pinned bool) (*Roster, error) {
	conv, err := s.conversationFor(ctx, a, conversationID)
	if err != nil {
		return nil, err
	}
	ref = strings.TrimSpace(ref)
	by, _ := a.askedBy()
	switch {
	case liveRef.MatchString(ref):
		err = s.pinLive(ctx, conv, ref, by, pinned)
	case !priorRef.MatchString(ref):
		err = fmt.Errorf("子 Agent 的引用不对：%s", cutRunes(ref, 40))
	case pinned:
		err = s.pinPrior(ctx, conv, ref, by)
	default:
		messageID, agentID := splitRef(ref)
		err = s.db.WithContext(ctx).Where("conversation_id = ? AND message_id = ? AND agent_id = ?", conv.ID, messageID, agentID).
			Delete(&AgentPin{}).Error
	}
	if err != nil {
		return nil, err
	}
	return s.Roster(ctx, a, conv.ID)
}

// lockPins 锁住会话这一行，再数存下来的置顶有几个；在事务里用，提交时放开。加置顶的、答完存置顶的都先过这里：
// 几个人同时点时一个一个来，不会一起越过 maxPins。
func lockPins(tx *gorm.DB, conversationID uint) (int, error) {
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Take(&Conversation{}, conversationID).Error; err != nil {
		return 0, err
	}
	var n int64
	err := tx.Model(&AgentPin{}).Where("conversation_id = ?", conversationID).Count(&n).Error
	return int(n), err
}

// pinPrior 把之前问题里的一个子 Agent 存进 agent_pins。
func (s *Service) pinPrior(ctx context.Context, conv *Conversation, ref, by string) error {
	prior, err := s.priorAgent(ctx, conv.ID, ref)
	if err != nil || prior.Pinned { // 已经置顶的再点一次：什么都不改
		return err
	}
	messageID, agentID := splitRef(ref)
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		n, err := lockPins(tx, conv.ID)
		if err != nil {
			return err
		}
		if t := s.turns.local(conv.ID); t != nil {
			n += len(t.pinned()) // 锁住以后再数：这一轮里的也要锁住才点得上（pinLive）
		}
		if n >= maxPins {
			return ErrTooManyPins
		}
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&AgentPin{ConversationID: conv.ID, MessageID: messageID,
			AgentID: agentID, Question: prior.Question, Snapshot: prior.Agent.Masked(), AnsweredAt: prior.At, PinnedBy: by}).Error
	})
}

// pinLive 给正在回答的这一轮里的子 Agent 记上（或去掉）置顶：它还没交报告，答完由 settlePins 存。
func (s *Service) pinLive(ctx context.Context, conv *Conversation, id, by string, pinned bool) error {
	t := s.turns.local(conv.ID)
	if t == nil {
		if state, _ := s.turns.state(ctx, conv.ID); state != nil {
			return ErrTurnElsewhere
		}
		return ErrPinClosed
	}
	if !pinned {
		return t.unpin(id)
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		n, err := lockPins(tx, conv.ID)
		if err != nil {
			return err
		}
		return t.pin(id, by, maxPins-n)
	})
}

// settlePins 答完时处理置顶：这一轮里点了置顶的存下来；之前置顶的被重启、这次又交了报告，就换成这次的。
// 存的就是运行记录（row）里的那一份。运行记录没存成（row 为 nil）时不动：没有能点开看的过程，主管也没法让它接着干。
func (s *Service) settlePins(ctx context.Context, conv *Conversation, reply *Message, t *liveTurn, row *RunTrace) {
	live := t.closePins()
	if row == nil || len(row.Agents) == 0 {
		return
	}
	agents, question := row.Agents, s.questionBefore(ctx, conv.ID, reply.ID)
	fill := func(p *AgentPin, i int) {
		p.MessageID, p.AgentID, p.Question = reply.ID, agents[i].ID, question
		p.Snapshot, p.AnsweredAt = agents[i], reply.CreatedAt
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockPins(tx, conv.ID); err != nil { // 这一轮里点的早就算进上限了，这里只排队、不再数
			return err
		}
		var pins []AgentPin
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "message_id", "agent_id").
			Where("conversation_id = ?", conv.ID).Find(&pins).Error; err != nil {
			return err
		}
		for i := range pins {
			next := latestRestart(agents, pins[i].ref())
			if next < 0 {
				continue
			}
			fill(&pins[i], next)
			if err := tx.Model(&pins[i]).Select("message_id", "agent_id", "question", "snapshot", "answered_at").
				Updates(&pins[i]).Error; err != nil {
				return err
			}
		}
		for i, snap := range agents {
			by, ok := live[snap.ID]
			if !ok {
				continue
			}
			pin := &AgentPin{ConversationID: conv.ID, PinnedBy: by}
			if next := latestRestart(agents, snap.ID); next >= 0 { // 点了置顶以后又重启过：存最后一次的
				i = next
			}
			fill(pin, i)
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(pin).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		log.Printf("会话 #%d：保存置顶的子 Agent 失败（不影响答复）：%v", conv.ID, err)
	}
}

// latestRestart 沿着“重启的哪一个”往后找，返回 ref 在这一轮里最后一次查完交报告的样子（agents 的下标）；
// 没重启过、或者重启的都没查完时返回 -1。agents 按派出的顺序排，重启的一定在原来那个后面。
func latestRestart(agents []agent.AgentSnapshot, ref string) int {
	line, latest := map[string]bool{ref: true}, -1
	for i, snap := range agents {
		if snap.RestartOf == "" || !line[snap.RestartOf] {
			continue
		}
		line[snap.ID] = true
		if snap.Solved() {
			latest = i
		}
	}
	return latest
}

// ---------- 这一轮里的置顶（内存，由 liveTurn.mu 保护） ----------

// pin 记下这一轮里的一个子 Agent 要置顶。room 是还能置顶几个（不算这一轮已经点了的）。
func (t *liveTurn) pin(id, by string, room int) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pinsClosed {
		return ErrPinClosed
	}
	if _, ok := t.pins[id]; ok {
		return nil
	}
	if !t.hasAgentLocked(id) {
		return fmt.Errorf("这一轮没有子 Agent %s", id)
	}
	if len(t.pins) >= room {
		return ErrTooManyPins
	}
	if t.pins == nil {
		t.pins = map[string]string{}
	}
	t.pins[id] = by
	return nil
}

func (t *liveTurn) unpin(id string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pinsClosed {
		return ErrPinClosed
	}
	delete(t.pins, id)
	return nil
}

// hasAgentLocked 判断这一轮派过这个编号的子 Agent（运行记录里有它的节点）。调用方持有锁。
func (t *liveTurn) hasAgentLocked(id string) bool {
	for _, e := range t.traces {
		if n, ok := e.Data.(agent.TraceNode); ok && n.Kind == agent.TraceAgent && n.Role == agent.RoleSubAgent && n.Agent == id {
			return true
		}
	}
	return false
}

// pinned 返回这一轮里已经点了置顶的编号。
func (t *liveTurn) pinned() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string{}, slices.Sorted(maps.Keys(t.pins))...) // 没有时是空列表，不是 null
}

// closePins 答完时取走这一轮的置顶，之后再点的一律请人重新点（那时名册里已经是之前问题里的引用）。
func (t *liveTurn) closePins() map[string]string {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pinsClosed = true
	return t.pins
}

// ---------- 主管能重启的 ----------

// splitRef 拆开之前问题里的引用（调用方已经用 priorRef 核对过写法）。
func splitRef(ref string) (messageID uint, agentID string) {
	m := priorRef.FindStringSubmatch(ref)
	if m == nil {
		return 0, ""
	}
	id, err := strconv.ParseUint(m[1], 10, 63)
	if err != nil {
		return 0, ""
	}
	return uint(id), m[2]
}

// priorAgents 读这个会话之前的问题里派过的子 Agent，主管重启用：置顶的全部在前面，
// 再是最近 priorAnswers 次回答里的（最近的在前，已经有更新一次的不重复列）。只读还在保留期里的运行记录。
func (s *Service) priorAgents(ctx context.Context, conversationID, beforeMessageID uint) []agent.PriorAgent {
	pins, err := s.pins(ctx, conversationID)
	if err != nil {
		log.Printf("会话 #%d：%v（不影响回答）", conversationID, err)
	}
	var out []agent.PriorAgent
	seen := map[string]bool{}
	for i := range pins {
		seen[pins[i].ref()] = true
		out = append(out, pins[i].prior())
	}
	var rows []RunTrace
	err = s.db.WithContext(ctx).Select("message_id", "agents", "created_at").
		Where("conversation_id = ? AND message_id < ? AND agents IS NOT NULL AND agents <> 'null'::jsonb", conversationID, beforeMessageID).
		Order("message_id DESC").Limit(priorAnswers).Find(&rows).Error
	if err != nil {
		log.Printf("会话 #%d：读之前的子 Agent 失败（不影响回答）：%v", conversationID, err)
		return out
	}
	answers := make([]answerAgents, len(rows))
	for i, row := range rows {
		answers[i] = answerAgents{MessageID: row.MessageID, CreatedAt: row.CreatedAt, Agents: row.Agents,
			Question: s.questionBefore(ctx, conversationID, row.MessageID)}
	}
	replaced := replacedAgents(answers)
	for _, answer := range answers {
		for i := len(answer.Agents) - 1; i >= 0; i-- {
			ref := agent.PriorRef(answer.MessageID, answer.Agents[i].ID)
			if !seen[ref] && !replaced[ref] {
				out = append(out, agent.PriorAgent{Ref: ref, Question: answer.Question, Agent: answer.Agents[i], At: answer.CreatedAt})
			}
		}
	}
	return out
}

func (p *AgentPin) prior() agent.PriorAgent {
	return agent.PriorAgent{Ref: p.ref(), Question: p.Question, Agent: p.Snapshot, At: p.AnsweredAt, Pinned: true}
}

// priorAgent 按引用读这个会话之前的问题里派过的一个子 Agent：先看置顶的，再看运行记录（保留 30 天）。
// 名册里列出来的都能这样找到，不限最近几次。
func (s *Service) priorAgent(ctx context.Context, conversationID uint, ref string) (*agent.PriorAgent, error) {
	missing := fmt.Errorf("找不到子 Agent %s（运行记录只保留 30 天，可能已经清掉了）", cutRunes(ref, 40))
	messageID, agentID := splitRef(ref)
	if messageID == 0 {
		return nil, missing
	}
	var pin AgentPin
	err := s.db.WithContext(ctx).Where("conversation_id = ? AND message_id = ? AND agent_id = ?", conversationID, messageID, agentID).
		Take(&pin).Error
	if err == nil {
		prior := pin.prior()
		return &prior, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("读取子 Agent 失败: %w", err)
	}
	var row RunTrace
	err = s.db.WithContext(ctx).Select("message_id", "agents", "created_at").
		Where("conversation_id = ? AND message_id = ?", conversationID, messageID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, missing
	}
	if err != nil {
		return nil, fmt.Errorf("读取子 Agent 失败: %w", err)
	}
	for _, snap := range row.Agents {
		if snap.ID == agentID {
			return &agent.PriorAgent{Ref: ref, Question: s.questionBefore(ctx, conversationID, messageID), Agent: snap, At: row.CreatedAt}, nil
		}
	}
	return nil, missing
}
