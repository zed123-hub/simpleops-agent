package agent

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// 本文件是“回答途中人还能说话”（设计第 2 步）的入口：回答还在跑时输入框不再锁住，
// 人可以再说一句（补充、改口、“先不查这个”），也可以回答主管发的询问卡片。
//
// 对话服务每轮回答建一个 Live，页面调接口时往里放（chat 包的 Interject / AnswerCard）；
// Runner 在每次调用主管的模型之前把还没交给它的话取出来，作为“用户补充”接在对话后面（inbox.go），
// 主管正在等子 Agent 或等卡片时（wait_agents）也会被叫醒。
//
// 没人看着的回答（任务、故障自动调查）没有 Live：不能插话，也不发询问卡片。

// HumanInput 是回答途中人说的一句话。
type HumanInput struct {
	Text string
	By   string // 谁说的
	At   time.Time
	// CardID 不为空表示是在回答这张询问卡片；Option 是点的第几个选项（从 0 起），打字回答时为 -1。
	CardID string
	Option int
}

// Live 是一轮回答里从页面来的输入。并发安全。
type Live struct {
	mu      sync.Mutex
	pending []HumanInput
	notify  chan struct{} // 有新输入时非阻塞地放一个信号
	cards   []*Card
	// Pause 在“卡片没人回答、别的活也干完了”、整轮停下来等人时调用（对话服务据此先让出全局并发名额），
	// 返回的函数在等到回答、接着干之前调用（重新领名额）。为 nil 表示不用做什么。
	Pause func() (resume func())
	// AllowCard 在发新的询问卡片之前调用（锁外），返回错误就不发：对话服务据此限制同一个人、整个服务同时有几个回答
	// 停着等卡片（等卡片时让出了并发名额，不限的话能一直开新的回答停着占内存）。为 nil 表示不限。
	AllowCard func() error
	// Asked 在发出一张询问卡片之后调用（锁外）：对话服务据此提醒不在页面上的提问人（chat/unseen.go）。为 nil 表示不用做什么。
	Asked func()
	// watch 在收下一句话、一个回答后立即调用（锁外）：运行记录记一笔、卡片的小字提示改状态（desk.onHuman）。
	watch func(in HumanInput, card *Card)
	// teller 是“用户点进子 Agent 直接对它说话”的去处（这一轮有子 Agent 时由 desk 登记，restart.go）。
	teller func(agentID, text, by string) (string, error)
}

// setWatcher 登记收到输入时要立即做的事（每轮一个 desk）。
func (l *Live) setWatcher(fn func(in HumanInput, card *Card)) {
	l.mu.Lock()
	l.watch = fn
	l.mu.Unlock()
}

// notifyWatcher 在锁外调用 watch；card 是回答的那张卡片的副本（没有时为 nil）。
func (l *Live) notifyWatcher(watch func(HumanInput, *Card), in HumanInput, card *Card) {
	l.signal()
	if watch != nil {
		watch(in, card)
	}
}

// NewLive 新建一轮回答的输入口。
func NewLive() *Live { return &Live{notify: make(chan struct{}, 1)} }

// errNoCard 表示要回答的卡片不存在或已经回答过了。
var errNoCard = errors.New("这张卡片不存在或已经回答过了")

// Interject 收下回答途中的一句话。有卡片在等回答时，这句话也算对最早那张卡片的回答（设计：可以不点选项直接打字）。
// 返回它回答了哪张卡片（没有时为空）。
func (l *Live) Interject(text, by string) string {
	text = strings.TrimSpace(text)
	if l == nil || text == "" {
		return ""
	}
	l.mu.Lock()
	in := HumanInput{Text: text, By: by, At: time.Now(), Option: -1}
	var answered *Card
	for _, c := range l.cards {
		if c.Status == CardWaiting {
			c.answer(-1, text, by)
			in.CardID = c.ID
			cp := *c
			answered = &cp
			break
		}
	}
	l.pending = append(l.pending, in)
	watch := l.watch
	l.mu.Unlock()
	l.notifyWatcher(watch, in, answered)
	return in.CardID
}

// AnswerCard 回答一张卡片：点了第 option 个选项（从 0 起），或者打字（option < 0，text 是打的字）。
// 返回选项的文字（打字时就是打的字）。
func (l *Live) AnswerCard(cardID string, option int, text, by string) (string, error) {
	if l == nil {
		return "", errNoCard
	}
	l.mu.Lock()
	var card *Card
	for _, c := range l.cards {
		if c.ID == cardID && c.Status == CardWaiting {
			card = c
		}
	}
	if card == nil {
		l.mu.Unlock()
		return "", errNoCard
	}
	if option >= len(card.Options) {
		l.mu.Unlock()
		return "", fmt.Errorf("卡片只有 %d 个选项", len(card.Options))
	}
	text = strings.TrimSpace(text)
	if option >= 0 {
		text = card.Options[option]
	}
	if text == "" {
		l.mu.Unlock()
		return "", errors.New("回答不能为空")
	}
	card.answer(option, text, by)
	in := HumanInput{Text: text, By: by, At: time.Now(), CardID: cardID, Option: option}
	l.pending = append(l.pending, in)
	cp := *card
	watch := l.watch
	l.mu.Unlock()
	l.notifyWatcher(watch, in, &cp)
	return text, nil
}

func (l *Live) signal() {
	select {
	case l.notify <- struct{}{}:
	default:
	}
}

// take 取走还没交给主管的话。
func (l *Live) take() []HumanInput {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.pending
	l.pending = nil
	return out
}

// hasPending 返回有没有还没交给主管的话。
func (l *Live) hasPending() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.pending) > 0
}

// wake 返回“有新输入”的信号通道；l 为 nil 时返回 nil（永远收不到）。
func (l *Live) wake() <-chan struct{} {
	if l == nil {
		return nil
	}
	return l.notify
}

// Cards 返回这一轮发过的卡片（副本），页面重新打开时据此显示。
func (l *Live) Cards() []Card {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Card, len(l.cards))
	for i, c := range l.cards {
		out[i] = *c
	}
	return out
}

// waitingCard 返回还在等回答的卡片数。
func (l *Live) waitingCards() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, c := range l.cards {
		if c.Status == CardWaiting {
			n++
		}
	}
	return n
}

// WaitingCards 返回还在等回答的卡片张数（对话服务数“停着等卡片的回答”用）。
func (l *Live) WaitingCards() int { return l.waitingCards() }

// addCard 登记一张新卡片，返回它的副本（编号 c1、c2……）。超过每轮上限时返回错误。
func (l *Live) addCard(question string, options []string, recommended int, pauses string) (*Card, error) {
	if l.AllowCard != nil && l.waitingCards() == 0 { // 这一轮已经有卡片在等的，再问一张不多占
		if err := l.AllowCard(); err != nil {
			return nil, err
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.cards) >= maxCardsPerTurn {
		return nil, fmt.Errorf("这一轮已经问了 %d 次，不能再问了：按已有的信息接着做，拿不准的写进答复的“需要人确认”", maxCardsPerTurn)
	}
	c := &Card{ID: fmt.Sprintf("c%d", len(l.cards)+1), Question: question, Options: options, Recommended: recommended,
		Pauses: pauses, Status: CardWaiting, Option: -1, AskedAt: time.Now()}
	l.cards = append(l.cards, c)
	cp := *c // 返回副本：页面随时可能回答，原件只在锁里改
	return &cp, nil
}

// expireCards 把还在等的卡片都标成“没人回答”（整轮结束时调用）。
func (l *Live) expireCards() []Card {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Card
	for _, c := range l.cards {
		if c.Status == CardWaiting {
			c.Status = CardExpired
			out = append(out, *c)
		}
	}
	return out
}

// maxCardsPerTurn 是一轮最多问几次（设计：免得反复打扰）。
const maxCardsPerTurn = 3

// 卡片的状态。
const (
	CardWaiting  = "waiting"  // 等回答
	CardAnswered = "answered" // 回答了
	CardExpired  = "expired"  // 整轮结束了也没人回答
)

// Card 是主管发给人的询问卡片：一个问题、2～4 个选项、一个推荐项。可以点选项，也可以直接打字回答。
type Card struct {
	ID          string   `json:"id"`
	Question    string   `json:"question"`
	Options     []string `json:"options"`
	Recommended int      `json:"recommended"`
	// Pauses 是等回答时停着的部分（主管写的，例如“比对两个环境的那部分”），页面显示给人看；别的活接着干。
	Pauses string `json:"pauses,omitempty"`
	Status string `json:"status"`
	// 回答：点了第几个选项（打字时为 -1）、回答的文字、谁答的、什么时候。
	Option     int       `json:"option"`
	Answer     string    `json:"answer,omitempty"`
	AnsweredBy string    `json:"answered_by,omitempty"`
	AskedAt    time.Time `json:"asked_at"`
	AnsweredAt time.Time `json:"answered_at,omitempty"`
}

// answer 记下回答。调用方持有 Live 的锁。
func (c *Card) answer(option int, text, by string) {
	c.Status, c.Option, c.Answer, c.AnsweredBy, c.AnsweredAt = CardAnswered, option, text, by, time.Now()
}
