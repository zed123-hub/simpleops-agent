package agent

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// 本文件是主管的“工作台”（desk）：它的收件箱和等待。
//
// 收件箱里有：子 Agent 的报告、消息、出错，程序的提醒（互相等），人在回答途中说的话、对询问卡片的回答。
// 主管怎么收到：
//   - 每次调用主管的模型之前，还没交给它的都接在对话后面（supervisorInjector）；
//   - 主管调 wait_agents 等的时候，有新东西就叫醒它，作为工具结果交给它；
//   - 主管写完答复时还有子 Agent 在跑、卡片没人回答、或者人刚又说了一句：Runner 先等，再把这些交给它接着干（runner.go）。
//
// 卡片没人回答、别的子 Agent 也都干完了：整轮停下来等人，
// 不再调用模型，并先让出全局并发名额（Live.Pause）。等太久（cardWaitLimit）还没人答，按已有结果收尾，也不调用模型。

const (
	defaultAgentWait = 2 * time.Minute  // wait_agents 不写时间时等多久
	maxAgentWait     = 10 * time.Minute // wait_agents 最多等多久
)

// cardWaitLimit 是卡片没人回答、别的活都干完以后最多等多久。过了按已有结果收尾（程序列结果，不调用模型）。
// 变量只为测试里改短。
var cardWaitLimit = 24 * time.Hour

var (
	// errNothingToWait 表示没有在跑的子 Agent、也没有等回答的卡片，不用等。
	errNothingToWait = errors.New("没有要等的")
	// errCardTimeout 表示卡片等了 cardWaitLimit 还没人回答。
	errCardTimeout = errors.New("询问卡片一直没人回答")
)

// planStatuses 是计划条目的状态。
var planStatuses = []string{"待查", "在查", "已确认", "已排除"}

// PlanItem 是主管列的计划里的一条：一个猜测或方向，和它现在的状态。
type PlanItem struct {
	Text   string `json:"text"`
	Status string `json:"status"`
}

// desk 是主管的工作台。
type desk struct {
	team     *team // nil 表示这一轮没有子 Agent
	live     *Live // nil 表示没人看着：不能插话、不发卡片
	trace    *Trace
	sink     event.Sink
	planning bool // 有没有列计划的工具（update_plan）

	mu        sync.Mutex
	plan      []PlanItem
	waitLimit time.Duration // 卡片的最长等待（测试里改短）
	paused    bool
}

func newDesk(tm *team, live *Live, trace *Trace, sink event.Sink) *desk {
	d := &desk{team: tm, live: live, trace: trace, sink: sink, waitLimit: cardWaitLimit}
	if live != nil {
		live.setWatcher(d.onHuman)
		if tm != nil {
			live.setTeller(tm.tellFromUser)
		}
	}
	return d
}

// onHuman 在人说了一句、回答了卡片时立即调用（不等主管来取）：运行记录里记一笔，卡片的小字提示改成“已回答”。
func (d *desk) onHuman(in HumanInput, card *Card) {
	text := in.Text
	if card != nil {
		text = fmt.Sprintf("回答卡片 %s「%s」：%s", card.ID, card.Question, in.Text)
		emit(d.sink, cardActivity(*card))
	}
	d.trace.Add(TraceNode{Kind: TraceInterject, Agent: MainAgent, From: "user", To: MainAgent, Text: text, Title: in.By})
}

// cardActivity 是一张卡片对应的小字提示（页面按 type=card 显示成卡片，Data 里是问题、选项、推荐项和回答）。
func cardActivity(c Card) event.Activity {
	status := map[string]string{CardWaiting: "等你回答", CardAnswered: "已回答", CardExpired: "没人回答"}[c.Status]
	return event.Activity{ID: "card-" + c.ID, Type: "card", Direction: "out", Title: c.Question, Status: status,
		Ref: &event.ActivityRef{Kind: "card", ID: c.ID}, Data: activityData(c)}
}

// pending 返回收件箱里有没有还没交给主管的东西。
func (d *desk) pending() bool {
	if d.live.hasPending() {
		return true
	}
	if d.team == nil {
		return false
	}
	d.team.mu.Lock()
	defer d.team.mu.Unlock()
	return len(d.team.inbox) > 0
}

// busy 返回还有没有子 Agent 在跑、或者没交给主管的东西（不算等回答的卡片：卡片可能一直没人答，见 hold.go）。
func (d *desk) busy() bool {
	return (d.team != nil && d.team.running() > 0) || d.pending()
}

// ready 返回现在该不该把收件箱交给等着的主管（wait_agents）：子 Agent 都交完了，或者来了真要主管拍板的事——
// 有子 Agent 在等主管回复、子 Agent 互相等、用户插话或回答卡片。普通的报告、发给主管的情况通报先攒着，一起交：
// 来一份叫醒一次，主管每次都要把整段对话重读一遍（rc.18 上一道分头查的题，主管调了 8 次模型，大半是这么来的）。
// 先看在跑的、再看收件箱：子 Agent 结束时标结束和放报告是同一把锁里做的（team.finishAgent），这里看到“都交完了”时报告已经在收件箱里。
func (d *desk) ready() bool {
	return d.team == nil || d.team.running() == 0 || d.team.needsSupervisor() || d.live.hasPending()
}

// outstanding 返回答复写完时还有没有没了结的事：在跑的子 Agent、等回答的卡片、没交给主管的东西。
// 顺序不能换：子 Agent 结束、卡片被回答时，都是在同一把锁里改状态、放进待收（team.finishAgent、Live.AnswerCard），
// 所以先看“在跑 / 在等”、最后看待收，两头不会都落空；反过来先看待收，看的时候还没进来、再看在跑时已经结束，
// 这一轮就提前收工，那份报告或回答没人收。
func (d *desk) outstanding() bool {
	return (d.team != nil && d.team.running() > 0) || d.live.waitingCards() > 0 || d.pending()
}

// collect 取走收件箱里的全部东西，写成一段交给主管的话；没有时返回空。
func (d *desk) collect() string {
	var parts []string
	if d.team != nil {
		for _, e := range d.team.takeEvents() {
			parts = append(parts, formatTeamEvent(e))
		}
	}
	for _, in := range d.live.take() {
		parts = append(parts, formatHuman(in, d.live))
	}
	return strings.Join(parts, "\n\n")
}

func formatTeamEvent(e teamEvent) string {
	switch e.kind {
	case "report":
		return fmt.Sprintf("【子 Agent %s「%s」交了报告】\n%s", e.from, agentText(e.title), agentText(e.text))
	case "error":
		return fmt.Sprintf("【子 Agent %s「%s」没查成】\n%s", e.from, agentText(e.title), agentText(e.text))
	case "message":
		if e.from == "" || e.from == MainAgent {
			return "【消息】" + agentText(e.text)
		}
		return fmt.Sprintf("【子 Agent %s「%s」发来消息】%s", e.from, agentText(e.title), agentLine(e.text))
	case "waiting":
		return fmt.Sprintf("【子 Agent %s「%s」在等你回复】它发给你的消息在前面。要它怎么接着查，用 message_agent 回它；"+
			"不用回就不管，它等一会儿会按已有的结果接着查。", e.from, agentText(e.title))
	case "deadlock":
		return "【程序提醒：子 Agent 在互相等】" + e.text
	default:
		return "【程序提醒】" + e.text
	}
}

// updatesSummary 把交给主管的新进展缩成一行给人看（运行记录里的“程序的提醒”）：只列程序加的【】标题
// （子 Agent 写的字里的【】已经换掉了，见 agentText），报告和消息正文在各自的节点里看。没有标题时截一段开头。
func updatesSummary(text string) string {
	var heads []string
	for _, m := range updateHeader.FindAllStringSubmatch(text, -1) {
		heads = append(heads, m[1])
	}
	if len(heads) == 0 {
		return truncateRunes(strings.Join(strings.Fields(text), " "), 120)
	}
	return truncateRunes(strings.Join(heads, "；"), 300)
}

var updateHeader = regexp.MustCompile(`【([^】]+)】`)

// formatHuman 把人说的话写给主管看，并提醒它怎么处理。
func formatHuman(in HumanInput, live *Live) string {
	who := in.By
	if who == "" {
		who = "用户"
	}
	if in.CardID != "" {
		question := ""
		for _, c := range live.Cards() {
			if c.ID == in.CardID {
				question = c.Question
			}
		}
		how := "打字回答"
		if in.Option >= 0 {
			how = "点了选项"
		}
		return fmt.Sprintf("【%s 回答了询问卡片 %s「%s」（%s）】%s", who, in.CardID, question, how, in.Text)
	}
	return fmt.Sprintf("【%s 在回答途中又说了一句】%s\n（结合原来的问题一起理解。如果是“先不查某个方向”，停掉对应的子 Agent、不再走那个方向，"+
		"按后面的要求接着干，最后的答复里说明哪些按要求没查。）", who, in.Text)
}

// wait 等到该叫醒主管（见 ready，最多 limit），返回攒下的新进展；等到时间还没交齐时先交已经到的（可能是空）。
// 没有要等的返回 errNothingToWait；只剩卡片在等时整轮停下（不调用模型），等太久返回 errCardTimeout。
func (d *desk) wait(ctx context.Context, limit time.Duration) (string, error) {
	if text := d.collectIfReady(); text != "" {
		return text, nil
	}
	running := 0
	if d.team != nil {
		running = d.team.running()
	}
	if running == 0 && d.live.waitingCards() == 0 {
		// 派活和等待写在同一步时，两个工具是同时执行的：稍等一下，让派活先登记上
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
		if d.team != nil {
			running = d.team.running()
		}
		if text := d.collectIfReady(); text != "" {
			return text, nil
		}
		if running == 0 && d.live.waitingCards() == 0 {
			return "", errNothingToWait
		}
	}
	var teamWake <-chan struct{}
	if d.team != nil {
		teamWake = d.team.wake
		d.team.setSupervisorWaiting(true)
		defer d.team.setSupervisorWaiting(false)
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	var resume func()
	defer func() { d.unpause(resume) }()
	for {
		// 只剩卡片在等、子 Agent 都干完了：整轮停下来等人，不再调用模型
		if !d.isPaused() && d.live.waitingCards() > 0 && (d.team == nil || d.team.running() == 0) {
			resume = d.pause()
			timer.Reset(d.waitLimit)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timer.C:
			if d.isPaused() {
				return "", errCardTimeout
			}
			return d.collect(), nil
		case <-teamWake:
		case <-d.live.wake():
		}
		if text := d.collectIfReady(); text != "" {
			return text, nil
		}
		// 醒来时已经没有要等的了（例如停掉了最后一个在跑的，报告上一步已经交过、收件箱是空的）：不再睡到时限。
		// 先看在跑的和卡片、再取收件箱，和 outstanding 一个顺序：反过来最后一份报告恰好落在中间时会丢
		if (d.team == nil || d.team.running() == 0) && d.live.waitingCards() == 0 {
			if text := d.collect(); text != "" {
				return text, nil
			}
			return "", errNothingToWait
		}
	}
}

// collectIfReady 在该叫醒主管时取走收件箱（collect），否则留着接着攒、返回空。
func (d *desk) collectIfReady() string {
	if !d.ready() {
		return ""
	}
	return d.collect()
}

// waitAll 在主管写完答复、还有没了结的事时调用：一直等到有新进展（子 Agent 的报告、插话、卡片的回答）。
// 子 Agent 每个最多 6 步，迟早会交报告；只剩卡片时整轮停着不调用模型，等太久返回 errCardTimeout。
func (d *desk) waitAll(ctx context.Context) (string, error) {
	for d.outstanding() {
		text, err := d.wait(ctx, maxAgentWait)
		if err != nil || text != "" {
			return text, err
		}
	}
	return "", errNothingToWait
}

// pause 让整轮停下来等卡片的回答：小字提示写明“已暂停，不调用模型”，让出全局并发名额。
func (d *desk) pause() func() {
	d.mu.Lock()
	d.paused = true
	d.mu.Unlock()
	d.trace.Add(TraceNode{Kind: TraceNote, Agent: MainAgent, Text: "询问卡片没人回答，别的活都干完了：整轮停下来等，不再调用模型"})
	emit(d.sink, event.Activity{ID: "card-wait", Type: "card.wait", Direction: "out",
		Title: "等你回答卡片，其余的活都干完了", Status: "已暂停，不调用模型", Ref: &event.ActivityRef{Kind: "card", ID: "wait"}})
	if d.live != nil && d.live.Pause != nil {
		return d.live.Pause()
	}
	return nil
}

func (d *desk) unpause(resume func()) {
	d.mu.Lock()
	was := d.paused
	d.paused = false
	d.mu.Unlock()
	if !was {
		return
	}
	emit(d.sink, event.Activity{ID: "card-wait", Type: "card.wait", Direction: "out",
		Title: "等你回答卡片，其余的活都干完了", Status: "已收到，接着干", Ref: &event.ActivityRef{Kind: "card", ID: "wait"}})
	if resume != nil {
		resume()
	}
}

func (d *desk) isPaused() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.paused
}

// agentSummary 是每个子 Agent 现在的状态（wait_agents 等到时间时给主管看）。
func (d *desk) agentSummary() string {
	if d.team == nil {
		return ""
	}
	return d.team.summary()
}

// ask 发一张询问卡片（ask_user）。
func (d *desk) ask(question string, options []string, recommended int, pauses string) (*Card, error) {
	if d.live == nil {
		return nil, errors.New("这次回答没人看着，不能问人：拿不准的写进答复的“需要人确认”")
	}
	question = strings.TrimSpace(question)
	var opts []string
	for _, o := range options {
		if o = truncateRunes(strings.TrimSpace(o), 40); o != "" {
			opts = append(opts, o)
		}
	}
	if question == "" || len(opts) < 2 || len(opts) > 4 {
		return nil, errors.New("卡片要有一个问题和 2～4 个选项")
	}
	if recommended < 0 || recommended >= len(opts) {
		recommended = 0
	}
	card, err := d.live.addCard(truncateRunes(question, 120), opts, recommended, truncateRunes(strings.TrimSpace(pauses), 80))
	if err != nil {
		return nil, err
	}
	d.trace.Add(TraceNode{Kind: TraceCard, Agent: MainAgent, From: MainAgent, To: "user",
		Text: fmt.Sprintf("%s（选项：%s；推荐：%s）", card.Question, strings.Join(card.Options, " / "), card.Options[card.Recommended])})
	emit(d.sink, cardActivity(*card))
	if d.live.Asked != nil {
		d.live.Asked()
	}
	return card, nil
}

// expireCards 在整轮结束时把没人回答的卡片标成“没人回答”。
func (d *desk) expireCards() {
	for _, c := range d.live.expireCards() {
		emit(d.sink, cardActivity(c))
	}
}

// updatePlan 更新计划（update_plan），页面上显示成一张小清单。返回条数。
func (d *desk) updatePlan(items []PlanItem) int {
	var clean []PlanItem
	for _, it := range items {
		it.Text = truncateRunes(strings.TrimSpace(it.Text), 80)
		if it.Text == "" {
			continue
		}
		if !contains(planStatuses, it.Status) {
			it.Status = planStatuses[0]
		}
		clean = append(clean, it)
		if len(clean) == 8 {
			break
		}
	}
	d.mu.Lock()
	first := d.plan == nil
	d.plan = clean
	d.mu.Unlock()
	lines := make([]string, len(clean))
	for i, it := range clean {
		lines[i] = it.Status + "：" + it.Text
	}
	d.trace.Add(TraceNode{Kind: TracePlan, Agent: MainAgent, Text: strings.Join(lines, "\n")})
	title := "列了计划"
	if !first {
		title = "更新了计划"
	}
	confirmed, ruled := 0, 0
	for _, it := range clean {
		switch it.Status {
		case "已确认":
			confirmed++
		case "已排除":
			ruled++
		}
	}
	emit(d.sink, event.Activity{ID: "plan", Type: "plan", Direction: "out", Title: title,
		Status: fmt.Sprintf("%d 个方向，确认 %d、排除 %d", len(clean), confirmed, ruled),
		Ref:    &event.ActivityRef{Kind: "plan", ID: "plan"}, Data: activityData(map[string]any{"items": clean})})
	return len(clean)
}

// planItems 返回现在的计划（副本），到上限存进度时用。
func (d *desk) planItems() []PlanItem {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]PlanItem(nil), d.plan...)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// supervisorInjector 在主管每次调用模型之前，把收件箱里还没交给它的东西接在对话后面。
type supervisorInjector struct {
	*adk.BaseChatModelAgentMiddleware
	desk *desk
}

func (m *supervisorInjector) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState,
	_ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	text := m.desk.collect()
	if text == "" {
		return ctx, state, nil
	}
	next := *state
	next.Messages = append(append([]*schema.Message(nil), state.Messages...), schema.UserMessage(updatesNote+text))
	return ctx, &next, nil
}

// updatesNote 是接在主管对话后面的“新进展”的开头。
const updatesNote = "【新进展】下面是你上一步之后收到的，结合着接着干：\n\n"

// stateTap 记下主管每次调用模型时的完整输入（含接进去的新进展、压缩以后的工具结果），
// 和模型这次的输出。模型输出中断要接着问、答复写完还要接着干时，从这里接（runner.go），不会丢掉中途接进去的话。
type stateTap struct {
	*adk.BaseChatModelAgentMiddleware
	mu   sync.Mutex
	last []*schema.Message // 最近一次调用模型的输入（不含系统提示词）
	full []*schema.Message // 最近一次调用模型的输入 + 输出
}

func newStateTap() *stateTap {
	return &stateTap{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}}
}

func (t *stateTap) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState,
	_ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	t.mu.Lock()
	t.last = withoutSystem(state.Messages)
	t.full = nil
	t.mu.Unlock()
	return ctx, state, nil
}

func (t *stateTap) AfterModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState,
	_ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	t.mu.Lock()
	t.full = withoutSystem(state.Messages)
	t.mu.Unlock()
	return ctx, state, nil
}

// input 返回最近一次调用模型的输入（副本），没有记到时返回 nil。
func (t *stateTap) input() []*schema.Message {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]*schema.Message(nil), t.last...)
}

// conversation 返回最近一次调用模型的输入加输出（副本），没有记到时返回 nil。
func (t *stateTap) conversation() []*schema.Message {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]*schema.Message(nil), t.full...)
}

// withoutSystem 去掉开头的系统提示词（重新创建 Agent 时会再加上）。
func withoutSystem(list []*schema.Message) []*schema.Message {
	out := make([]*schema.Message, 0, len(list))
	for _, m := range list {
		if m != nil && m.Role == schema.System {
			continue
		}
		out = append(out, m)
	}
	return out
}
