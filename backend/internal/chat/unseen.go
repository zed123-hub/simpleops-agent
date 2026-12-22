package chat

import (
	"context"
	"slices"
	"strings"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
)

// 本文件是“提问的人不在页面上时告诉他一声”（网页提醒，docs/design/30）。
//
// 只管故障、任务运行页里的对话：它们不在侧栏的会话列表里，人问完去看别的，答完了也不知道。
// 普通会话在侧栏里，列表上看得到“回答中”，不提醒。提醒只给提问的人；写什么、点开去哪由故障、任务服务定（SetUnseenHook）。
//
// “在不在页面上”按这一轮的进度有没有人在看算（liveTurn.viewers）：关掉页面、切到别的会话、去别的页面，连接都会断开。

// Unseen 是一件提问的人没看到的事：答完了，或者有询问卡片在等他回答。
type Unseen struct {
	ConversationID uint
	Kind           string // 会话种类：KindIncident、KindTask
	User           string // 提问的人（登录的用户名）
	Question       string // 在等他回答的询问卡片上的问题；为空表示答完了
	Answer         string // 答复正文（Markdown）
	Error          string // 没答成的原因
}

// SetUnseenHook 接上提问的人不在页面上时要做的事。服务启动时设一次。
func (s *Service) SetUnseenHook(fn func(ctx context.Context, u Unseen)) { s.unseen = fn }

// tellAsker 把提问的人没看到的事告诉他。
func (s *Service) tellAsker(ctx context.Context, t *liveTurn, conv *Conversation, u Unseen) {
	if s.unseen == nil || (conv.Kind != KindIncident && conv.Kind != KindTask) {
		return
	}
	u.ConversationID, u.Kind, u.User = conv.ID, conv.Kind, t.askedBy
	s.unseen(context.WithoutCancel(ctx), u)
}

// tellAnswered 在网页回答答完后调用：答完那一刻提问的人没在看就告诉他。点了停止的、服务重启打断的不说。
func (s *Service) tellAnswered(ctx context.Context, t *liveTurn, conv *Conversation, reply *Message) {
	if reply == nil || reply.Stopped || slices.Contains(reply.SeenBy, t.askedBy) {
		return
	}
	s.tellAsker(ctx, t, conv, Unseen{Answer: reply.Content, Error: reply.Error})
}

// tellAsking 有询问卡片在等回答、提问的人又不在页面上时提醒他，每张卡片只提醒一次。
// 发出卡片时、整轮停下来等人时各看一次：发的时候他在、没点就走开的，停下来时再提醒。
func (s *Service) tellAsking(ctx context.Context, t *liveTurn, conv *Conversation) {
	if slices.Contains(t.viewers(), t.askedBy) {
		return
	}
	var questions []string
	for _, c := range t.live.Cards() {
		if c.Status == agent.CardWaiting && t.tellOnce(c.ID) {
			questions = append(questions, c.Question)
		}
	}
	if len(questions) > 0 {
		s.tellAsker(ctx, t, conv, Unseen{Question: strings.Join(questions, "\n")})
	}
}

// tellOnce 返回这张卡片是不是还没提醒过，并记下已经提醒。
func (t *liveTurn) tellOnce(cardID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if slices.Contains(t.toldCards, cardID) {
		return false
	}
	t.toldCards = append(t.toldCards, cardID)
	return true
}
