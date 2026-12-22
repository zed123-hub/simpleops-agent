package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/cloudwego/eino/components/tool"

	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// 本文件是多 Agent 编排（设计第 1、2 步）的“团队”：主管 Agent 派出的子 Agent 都登记在这里。
//
// 一次回答怎么走（设计“一次回答怎么走”）：
//
//	主管读问题 → 自己判断派不派（派活是它手里的一个工具，和查指标一样由它决定调不调）
//	  → dispatch_agent 派出子 Agent（每个一件活、按活起标题，同时最多 6 个（设定里能往下调），整轮最多两轮）
//	  → 子 Agent 各自查：有交集时直接互发消息（send_message），要人确认的事先告诉主管
//	  → 交回 800 字以内的报告 → 主管用 wait_agents 收报告和消息，需要时再派、发消息调整范围、停掉不用查的
//	  → 主管写结论
//
// 子 Agent 都是在后台并发跑的独立 Agent（自己的上下文、主管指定的一部分只读工具、用查询模型），
// 不用 Eino 的 NewAgentTool：那种做法主管调用工具时会一直卡着等子 Agent 跑完，中途没法发消息、停掉、接人的插话。
//
// 所有 Agent 共用：同一套只读工具（只读门、死命令门、白名单都在工具层，子 Agent 绕不过去）、同一个证据记录器（编号统一）、
// 同一份预算（子 Agent 从主管的额度里领，见 budgetGuard.reserve）、同一份查询缓存（同样的参数查过就直接拿结果，cache.go）。
// 点停止或到上限时，团队的 context 一起取消，所有子 Agent 一起停。
//
// 程序兜底的规矩不靠模型自觉：同时最多 TeamOptions.MaxRunning 个（设定里调，默认 6、最多 6）、子 Agent 不能再派活也不能问人、
// 额度在空位之间平均分；没人看着时还有：整轮最多 maxDispatchRounds 轮、每个子 Agent 最多 subAgentMaxIterations 轮、
// 每轮最多发 maxAgentMessages 条消息（有人看着的网页回答不限这三项，和主管一样，见 team.capped）。

const (
	// DefaultMaxRunning、MaxMaxRunning 是“同时最多几个子 Agent”的默认值和能设的最大值（设定 › 并发与重试，能往下调）。
	// 依据：主流的调研型多 Agent 一般同时 3～5 个；SimpleOps 的瓶颈在被管环境（同一台主机同时只跑 2 条命令、
	// 小机器上的监控）、模型厂商的限流（全局同时 3 个回答 × 子 Agent 数）和 token（每个子 Agent 走满 6 步约 3～5 万）。
	// 默认就用上限 6。
	DefaultMaxRunning     = 6
	MaxMaxRunning         = 6
	maxDispatchRounds     = 2    // 整轮最多派几轮（这一轮的都交了报告以后再派算新的一轮）；没人看着时才生效（team.capped）
	subAgentMaxIterations = 6    // 每个子 Agent 最多几轮“想 → 调工具”；没人看着时才生效
	maxAgentMessages      = 5    // 每个子 Agent 一轮最多发几条消息；没人看着时才生效
	agentMessageRunes     = 300  // 每条消息最多多少字
	agentReportRunes      = 1500 // 报告最多留多少字（要求 800 字以内，留点余量）
	// minAgentTokens 是有 token 上限时一个子 Agent 至少要领到的额度：子 Agent 一次调用光输入就要一万上下（提示词、环境说明、
	// 工具说明），领得比这少，派出去连一步都查不了。上限生效时领不到这么多就不派（budgetGuard.reserve）。
	// 这是额度快用完时的安全闸，不是“上限小就不派”：派不派由主管定，主管不按上限决定委派。
	minAgentTokens = 20000
)

// TeamOptions 是这一轮的多 Agent 设置（对话服务按环境的“允许派子 Agent”开关填）。
type TeamOptions struct {
	// Enabled 为 true 时主管可以派子 Agent（token 上限小到一个都派不出去时除外，见 teamOffReason）。关掉就是 rc.17 的单 Agent。
	Enabled bool
	// Review 为 true 时主管查得多（派过子 Agent 或查了 3 次以上）要在写答复前把结论要点交复核员（review.go）。
	Review bool
	// MaxRunning 是同时最多几个子 Agent（1～MaxMaxRunning），0 表示默认 DefaultMaxRunning。
	MaxRunning int
	// PriorAgents 是这个会话之前的问题里派过的子 Agent（都已解决、已释放），主管可以重启它们接着查（restart_agent）。
	PriorAgents []PriorAgent
	// RestartNow 不为空表示用户点进一个已解决的子 Agent 直接对它说了话：这一轮一开始就按上次的进度重启它（restart.go）。
	RestartNow *RestartRequest
	// Watched 告诉这一轮现在有没有人看着（网页回答：页面开着，或者关掉还不到 1 分钟）。返回 true 时子 Agent 不限步数、
	// 消息条数和派活批数，和主管一样（有人看着的会话，上限不该限制子 Agent 的能力）；
	// 返回 false 时回到 subAgentMaxIterations、maxAgentMessages、maxDispatchRounds 这些上限。
	// 为 nil 表示从头到尾没人看着（任务、故障自动调查），上限一直生效。同时最多几个（MaxRunning）不受它影响。
	Watched func() bool
}

// maxRunning 返回这一轮同时最多几个子 Agent。
func (o TeamOptions) maxRunning() int {
	switch {
	case o.MaxRunning <= 0:
		return DefaultMaxRunning
	case o.MaxRunning > MaxMaxRunning:
		return MaxMaxRunning
	}
	return o.MaxRunning
}

// capped 返回子 Agent 的步数、消息条数、派活批数上限现在生不生效：没人看着时生效（TeamOptions.Watched）。
// 从头到尾没人看着的回答（任务、故障自动调查）没有 watched，一直生效。
func (tm *team) capped() bool { return tm.watched == nil || !tm.watched() }

// unwatchedNote 是上限拦下时写在原因前面的一句：网页回答只有页面关掉以后才会被拦，说清楚为什么这时有上限了。
func (tm *team) unwatchedNote() string {
	if tm.watched == nil {
		return ""
	}
	return "页面已经关掉，没人看着时"
}

// 子 Agent 的状态（页面上显示）。
const (
	agentRunning = "running" // 查询中
	agentDone    = "done"    // 已交报告
	agentError   = "error"   // 出错
	agentStopped = "stopped" // 被停掉
)

var agentStatusText = map[string]string{
	agentRunning: "查询中", agentDone: "已交报告", agentError: "出错", agentStopped: "被停掉",
}

// teamEvent 是交给主管的一件事：子 Agent 的报告、消息、出错，程序的提醒（互相等）。
type teamEvent struct {
	kind  string // report / message / error / waiting（在等主管回复）/ deadlock / note
	from  string // 子 Agent 编号（程序提醒为空）
	title string // 子 Agent 的标题
	text  string
}

// agentMessage 是发给某个子 Agent 的一条消息。
type agentMessage struct {
	from, fromTitle, text string
}

// subAgent 是一个子 Agent。字段由 team.mu 保护。
type subAgent struct {
	id, title string
	brief     string   // 派活内容（目标、交什么、用哪些工具、别查什么）
	toolNames []string // 能用的工具
	round     int
	status    string
	report    string
	errText   string
	steps     int
	usage     Usage
	traceID   string
	cancel    context.CancelCauseFunc
	reserved  int // 从主管额度里领的 token（结束时换成实际用量）
	inbox     []agentMessage
	wake      chan struct{}
	sent      int // 发了几条消息
	done      chan struct{}
	records   []toolRecord
	// restartOf 不为空表示它是重启的哪个子 Agent（restart.go），写成“第几条消息/编号”，例如 "m42/A1"；本轮内重启写本轮编号。
	restartOf string
	// job、asked、prev、queries 是重启过的才有：最早派给它的活、这次重启让它做的事、重启之前最近交的报告、
	// 用过的查法（AgentSnapshot 的同名字段）。
	job, asked, prev string
	queries          []PastQuery
	// launchTitle 是派出时那条小字提示的标题（“派给「…」”或“重启「…」”），之后改状态时沿用。
	launchTitle string
}

// team 是一轮回答里的多 Agent 团队。
type team struct {
	ctx        context.Context // 这一轮的 context：停止、到上限时取消，子 Agent 一起停
	runner     *Runner
	model      ModelChoice     // 子 Agent 用的模型：查询模型，没设就用本轮模型
	tools      []tool.BaseTool // 主管能用的查询工具（原始的，没套重复检测和缓存），子 Agent 从里面分
	label      func(string) string
	guard      *budgetGuard // 主管的额度（nil 表示不限 token）
	cache      *queryCache
	recorder   *evidence.Recorder
	trace      *Trace
	sink       event.Sink
	subPrompt  func(sa *subAgent) string // 子 Agent 的系统提示词
	clock      func() string             // 接在派活后面的当前时间（clockNote），nil 表示不接
	toolBudget int                       // 子 Agent 工具结果的压缩门槛
	selector   func() *toolSelector      // 工具目录（接的 MCP 工具多时），nil 表示不用
	// subIsQuery 为 true 表示子 Agent 用的是查询模型（用量按查询模型记，见 Usage.Query）
	subIsQuery bool
	maxRunning int // 同时最多几个子 Agent
	// watched 不为 nil 时，子 Agent 的步数、消息条数、派活批数上限只在它返回 false（没人看着）时生效（见 capped）
	watched func() bool

	mu        sync.Mutex
	agents    []*subAgent
	rounds    int
	inbox     []teamEvent
	wake      chan struct{}     // 主管的收件箱有新东西
	waitingOn map[string]string // 谁在等谁的回复（互等检测，deadlock.go）
	waitSince map[string]time.Time
	reported  map[string]bool // 已经提醒过主管的互相等（同一个环只提醒一次）
	msgSeq    int
	wg        sync.WaitGroup
	// closed 是 stopAll 以后的“已收工”：之后不再起新的子 Agent。
	closed bool
	// restarted 记着这一轮重启过的之前问题里的子 Agent（PriorAgent.Ref）：同一个一轮只能重启一次。
	restarted map[string]bool
}

// newTeam 创建团队。调用方保证 model.Model 不为空。
func newTeam(ctx context.Context, r *Runner, model ModelChoice, base []tool.BaseTool, label func(string) string,
	guard *budgetGuard, cache *queryCache, recorder *evidence.Recorder, trace *Trace, sink event.Sink) *team {
	return &team{ctx: ctx, runner: r, model: model, tools: base, label: label, guard: guard, cache: cache,
		recorder: recorder, trace: trace, sink: sink, wake: make(chan struct{}, 1),
		waitingOn: map[string]string{}, waitSince: map[string]time.Time{}}
}

// clockLine 是接在派活后面的当前时间（没设 clock 时为空）。
func (tm *team) clockLine() string {
	if tm.clock == nil {
		return ""
	}
	return tm.clock()
}

// signal 叫醒主管（非阻塞）。
func (tm *team) signal() {
	select {
	case tm.wake <- struct{}{}:
	default:
	}
}

// push 往主管的收件箱放一件事。调用方不持有锁。
func (tm *team) push(e teamEvent) {
	tm.mu.Lock()
	tm.inbox = append(tm.inbox, e)
	tm.mu.Unlock()
	tm.signal()
}

// takeEvents 取走主管收件箱里的事。
func (tm *team) takeEvents() []teamEvent {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	out := tm.inbox
	tm.inbox = nil
	return out
}

// needsSupervisor 返回收件箱里有没有要主管马上处理的事：有子 Agent 在等主管回复、子 Agent 互相等（desk.ready）。
func (tm *team) needsSupervisor() bool {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	for _, e := range tm.inbox {
		if e.kind == "waiting" || e.kind == "deadlock" {
			return true
		}
	}
	return false
}

// running 返回还在跑的子 Agent 数。
func (tm *team) running() int {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return tm.runningLocked()
}

func (tm *team) runningLocked() int {
	n := 0
	for _, a := range tm.agents {
		if a.status == agentRunning {
			n++
		}
	}
	return n
}

// find 按编号或标题找子 Agent（模型有时写标题）。调用方持有锁。
func (tm *team) find(ref string) *subAgent {
	ref = strings.TrimSpace(ref)
	for _, a := range tm.agents {
		if strings.EqualFold(a.id, ref) || a.title == ref || "「"+a.title+"」" == ref {
			return a
		}
	}
	return nil
}

// dispatchRequest 是派活的参数（dispatch_agent 工具，设计的“派活四要素”）。
type dispatchRequest struct {
	Title       string   `json:"title"`       // 按活起的标题，例如“查 db01 磁盘和 IO”
	Goal        string   `json:"goal"`        // 目标：要弄清楚什么
	Deliverable string   `json:"deliverable"` // 交什么（默认：结论 + 证据编号 + 没查到什么）
	Tools       []string `json:"tools"`       // 用哪些工具（不写就是主管能用的全部查询工具）
	Avoid       string   `json:"avoid"`       // 别查什么
	Context     string   `json:"context"`     // 主管已经知道的、和这件活有关的情况（相关的记忆、前面查到的编号）
}

// dispatch 派出一个子 Agent，立即返回（子 Agent 在后台跑）。超过规矩时返回给模型看的错误。
func (tm *team) dispatch(req dispatchRequest) (*subAgent, error) {
	req.Title = truncateRunes(agentLine(req.Title), 40)
	req.Goal = strings.TrimSpace(req.Goal)
	if req.Title == "" || req.Goal == "" {
		return nil, errors.New("派活要写标题（按活起，例如“查 db01 磁盘和 IO”）和目标")
	}
	toolNames, unknown := tm.pickTools(req.Tools)
	if len(toolNames) == 0 {
		return nil, fmt.Errorf("没有能派给它的工具（写的这些本轮都没有：%s）", strings.Join(unknown, "、"))
	}
	brief := renderBrief(req, toolNames, tm.label)
	if unknown != nil {
		brief += "\n\n（主管还写了这些工具，但本轮没有：" + strings.Join(unknown, "、") + "）"
	}
	tm.mu.Lock()
	sa, err := tm.startLocked(req.Title, brief, toolNames, "", "派活")
	tm.mu.Unlock()
	if err != nil {
		return nil, err
	}
	tm.launch(sa, "派给「"+sa.title+"」")
	return sa, nil
}

// startLocked 按整轮的规矩登记一个新的子 Agent（调用方持有 tm.mu）。派活和重启都走这里，规矩一样
// （以前重启不数批次，靠重启能一直起新的子 Agent）：
//   - 这一轮已经停了（点了停止、到了上限、已经收工）不再起；
//   - 同时最多 tm.maxRunning 个；
//   - 上一批都交了报告以后再起算新的一批，没人看着时整轮最多 maxDispatchRounds 批、一共最多 maxDispatchRounds × 同时几个
//     （有人看着时不限，见 capped）；
//   - 有 token 上限时从主管的额度里领一份：剩余额度在“还空着的位置 + 主管自己”之间平均分（同时最多 6 个时每个领 1/7），
//     不到 minAgentTokens 时在不超过剩余一半的前提下补到 minAgentTokens，上限生效时还是不够就不起。
//     子 Agent 用本地模型时不领（不按 token 算）。
//
// verb 是“派活”或“重启”，写进给模型看的错误里。
func (tm *team) startLocked(title, brief string, toolNames []string, restartOf, verb string) (*subAgent, error) {
	if err := tm.ctx.Err(); err != nil || tm.closed {
		return nil, fmt.Errorf("这一轮已经停止，不能再%s", verb)
	}
	running := tm.runningLocked()
	if running >= tm.maxRunning {
		return nil, fmt.Errorf("已经有 %d 个子 Agent 在查（最多同时 %d 个）：先用 wait_agents 等它们交报告", running, tm.maxRunning)
	}
	newBatch := running == 0 // 上一批的都交了报告以后再起，算新的一批
	// 总数也要管：只要有一个一直在查，后派的都算同一批，光数批次拦不住一个接一个地派
	// 有人看着时不数，批次照样记着：页面关掉以后按已经派过的批数和个数算
	if tm.capped() && ((newBatch && tm.rounds >= maxDispatchRounds) || len(tm.agents) >= maxDispatchRounds*tm.maxRunning) {
		return nil, fmt.Errorf("%s整轮最多派 %d 批、一共 %d 个子 Agent（重启也算），已经派满：根据已有的报告自己查完或者直接写结论",
			tm.unwatchedNote(), maxDispatchRounds, maxDispatchRounds*tm.maxRunning)
	}
	reserved := 0
	if !tm.model.Local {
		free := max(tm.maxRunning-running, 1)
		n, ok := tm.guard.reserve(free+1, minAgentTokens)
		if !ok {
			return nil, fmt.Errorf("剩下的 token 额度不够再%s子 Agent（每个至少要 %s，还剩约 %s）：自己查或者根据已有的结果写结论",
				verb, formatTokenCount(minAgentTokens), formatTokenCount(tm.guard.remaining()))
		}
		reserved = n
	}
	if newBatch {
		tm.rounds++
	}
	sa := &subAgent{id: fmt.Sprintf("A%d", len(tm.agents)+1), title: title, brief: brief, toolNames: toolNames, round: tm.rounds,
		status: agentRunning, wake: make(chan struct{}, 1), done: make(chan struct{}), restartOf: restartOf, reserved: reserved}
	tm.agents = append(tm.agents, sa)
	return sa, nil
}

// launch 让登记好的子 Agent 在后台跑起来，记进运行记录、推一条小字提示。
func (tm *team) launch(sa *subAgent, title string) {
	ctx, cancel := context.WithCancelCause(tm.ctx)
	tm.mu.Lock()
	sa.cancel, sa.launchTitle = cancel, title
	tm.mu.Unlock()
	sa.traceID = tm.trace.Add(TraceNode{Kind: TraceAgent, Agent: sa.id, Role: RoleSubAgent, Title: sa.title,
		Status: agentRunning, Model: tm.model.Name, Text: sa.brief, RestartOf: sa.restartOf})
	tm.activity(event.Activity{ID: "agent-" + sa.id, Type: "agent.dispatch", Direction: "out",
		Title: title, Status: agentStatusText[agentRunning], Ref: &event.ActivityRef{Kind: "agent", ID: sa.id}})
	tm.wg.Add(1)
	go func() {
		defer tm.wg.Done()
		tm.runAgent(ctx, sa)
	}()
}

// pickTools 从主管能用的查询工具里挑出派给子 Agent 的（不写就是全部），返回挑中的和本轮没有的。
// 个人记忆的工具不派（subAgentWithheld）。
func (tm *team) pickTools(names []string) (picked, unknown []string) {
	have := map[string]bool{}
	var all []string
	for _, bt := range tm.tools {
		if info, err := bt.Info(tm.ctx); err == nil && info != nil && !subAgentWithheld(info.Name) {
			have[info.Name] = true
			all = append(all, info.Name)
		}
	}
	if len(names) == 0 {
		return all, nil
	}
	seen := map[string]bool{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		switch {
		case name == "" || seen[name]:
		case have[name]:
			seen[name] = true
			picked = append(picked, name)
		default:
			unknown = append(unknown, name)
		}
	}
	return picked, unknown
}

// renderBrief 把派活参数写成交给子 Agent 的第一条消息。
func renderBrief(req dispatchRequest, toolNames []string, label func(string) string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "你的活：%s\n\n目标：%s\n", req.Title, req.Goal)
	deliverable := strings.TrimSpace(req.Deliverable)
	if deliverable == "" {
		deliverable = "结论 + 证据编号 + 没查到什么"
	}
	fmt.Fprintf(&b, "交什么：%s\n", deliverable)
	labels := make([]string, len(toolNames))
	for i, n := range toolNames {
		labels[i] = n
		if l := label(n); l != "" && l != n {
			labels[i] = n + "（" + l + "）"
		}
	}
	fmt.Fprintf(&b, "用这些工具：%s\n", strings.Join(labels, "、"))
	if avoid := strings.TrimSpace(req.Avoid); avoid != "" {
		fmt.Fprintf(&b, "别查：%s\n", avoid)
	}
	if ctx := strings.TrimSpace(req.Context); ctx != "" {
		fmt.Fprintf(&b, "\n主管告诉你的相关情况：\n%s\n", ctx)
	}
	return strings.TrimRight(b.String(), "\n")
}

// finishAgent 记下子 Agent 的结果，把报告交给主管。
//
// 标成结束和把报告放进主管的收件箱在同一把锁里做：分两步的话中间有一小段“没有子 Agent 在跑、收件箱也是空的”，
// 主管这时交复核（review.go）或者写完答复（desk.outstanding），会当成报告都收齐了——复核员看不到这份报告，
// 答复写出来以后报告才到，又得整份重写。
func (tm *team) finishAgent(sa *subAgent, status, report, errText string) {
	tm.mu.Lock()
	if sa.status != agentRunning { // 已经被停掉了
		tm.mu.Unlock()
		return
	}
	sa.status, sa.report, sa.errText = status, report, errText
	delete(tm.waitingOn, sa.id)
	switch status {
	case agentDone:
		tm.inbox = append(tm.inbox, teamEvent{kind: "report", from: sa.id, title: sa.title, text: report})
	case agentError:
		tm.inbox = append(tm.inbox, teamEvent{kind: "error", from: sa.id, title: sa.title, text: firstNonEmptyText(report, errText)})
	}
	// 还没收的消息转给主管（设计：消息发给了已经结束的子 Agent，自动转给主管）
	for _, m := range sa.inbox {
		tm.inbox = append(tm.inbox, teamEvent{kind: "message", from: m.from, title: m.fromTitle,
			text: fmt.Sprintf("（原本发给已经结束的「%s」，转给你）%s", sa.title, m.text)})
	}
	sa.inbox = nil
	tm.mu.Unlock()
	defer tm.signal()

	tm.trace.Update(sa.traceID, func(n *TraceNode) {
		n.Status = status
		n.Report = truncateRunes(report, traceTextRunes)
		n.Error = truncateRunes(errText, traceTextRunes)
	})
	tm.activity(event.Activity{ID: "agent-" + sa.id, Type: "agent.dispatch", Direction: "out",
		Title: sa.launchTitle, Status: agentStatusText[status], Ref: &event.ActivityRef{Kind: "agent", ID: sa.id}})
	switch status {
	case agentDone:
		tm.activity(event.Activity{ID: "agent-" + sa.id + "-report", Type: "agent.report", Direction: "in",
			Title: "「" + sa.title + "」交了报告", Status: agentStatusText[agentDone], Ref: &event.ActivityRef{Kind: "agent", ID: sa.id}})
	case agentError:
		tm.activity(event.Activity{ID: "agent-" + sa.id + "-report", Type: "agent.report", Direction: "in",
			Title: "「" + sa.title + "」没查成", Status: agentStatusText[agentError], Ref: &event.ActivityRef{Kind: "agent", ID: sa.id}})
	}
}

// afterAgent 在子 Agent 的 goroutine 退出时调用（不管是交了报告、出错还是被停掉）：
// 把领的额度换成实际用量，运行记录里记下用量、步数和耗时。
func (tm *team) afterAgent(sa *subAgent) {
	tm.mu.Lock()
	spent, steps := sa.usage, sa.steps
	tm.mu.Unlock()
	tm.guard.release(sa.reserved, spent, tm.model.Local)
	tm.trace.Update(sa.traceID, func(n *TraceNode) {
		n.Steps = steps
		n.InputTokens, n.OutputTokens, n.Tokens = spent.InputTokens, spent.OutputTokens, spent.Total()
		n.DurationMS = tm.trace.Elapsed() - n.StartMS
	})
	close(sa.done)
}

// stop 停掉一个子 Agent（主管调 stop_agent，或者人说“先不查这个”以后主管决定的）。
func (tm *team) stop(ref, reason string) (*subAgent, error) {
	tm.mu.Lock()
	sa := tm.find(ref)
	if sa == nil {
		tm.mu.Unlock()
		return nil, fmt.Errorf("没有叫 %s 的子 Agent", ref)
	}
	if sa.status != agentRunning {
		tm.mu.Unlock()
		return sa, fmt.Errorf("「%s」已经%s，不用停", sa.title, agentStatusText[sa.status])
	}
	sa.status = agentStopped
	sa.errText = reason
	delete(tm.waitingOn, sa.id)
	cancel := sa.cancel
	tm.mu.Unlock()
	cancel(errAgentStopped)
	// 停掉的不走 finishAgent（没有报告要交），也要叫醒主管：停掉的可能是最后一个在跑的，
	// 主管攒着的报告这时就该交了（desk.ready；不叫醒的话，同一步 stop_agent + wait_agents 会一直睡到时限）
	tm.signal()
	tm.trace.Update(sa.traceID, func(n *TraceNode) {
		n.Status = agentStopped
		n.Error = truncateRunes(reason, traceTextRunes)
	})
	tm.activity(event.Activity{ID: "agent-" + sa.id, Type: "agent.dispatch", Direction: "out",
		Title: sa.launchTitle, Status: agentStatusText[agentStopped], Ref: &event.ActivityRef{Kind: "agent", ID: sa.id}})
	title := "告诉「" + sa.title + "」不用查了"
	if reason != "" {
		title += "：" + truncateRunes(reason, 40)
	}
	tm.activity(event.Activity{ID: "agent-" + sa.id + "-stop", Type: "agent.stop", Direction: "out",
		Title: title, Status: "已停掉", Ref: &event.ActivityRef{Kind: "agent", ID: sa.id}})
	return sa, nil
}

// errAgentStopped 是子 Agent 被主管停掉时 context 的原因。
var errAgentStopped = fmt.Errorf("被主管停掉（%w）", context.Canceled)

// stopAll 停掉所有还在跑的子 Agent（这一轮结束、到上限、出错时），并等它们退出。reason 是为什么停，写进它们的面板。
func (tm *team) stopAll(reason string) {
	tm.mu.Lock()
	tm.closed = true // 收工：之后再来的派活、重启一律不起（工具节点收尾时晚到的 dispatch_agent 也起不来）
	var cancels []context.CancelCauseFunc
	for _, a := range tm.agents {
		if a.status == agentRunning && a.cancel != nil {
			cancels = append(cancels, a.cancel)
		}
	}
	tm.mu.Unlock()
	for _, c := range cancels {
		c(&turnEnded{reason})
	}
	done := make(chan struct{})
	go func() { tm.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		log.Printf("多 Agent：有子 Agent 10 秒内没退出（不影响保存答复）")
	}
}

// usage 返回子 Agent 一共用掉的 token。
func (tm *team) usage() Usage {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	var total Usage
	for _, a := range tm.agents {
		total.merge(a.usage) // 思考时长不算进本轮的“思考了 N 秒”：几个子 Agent 是同时想的，加起来没有意义
	}
	return total
}

// records 返回子 Agent 查到的结果和交的报告（到上限时整理阶段性答复用）。
func (tm *team) records() []toolRecord {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	var out []toolRecord
	for _, a := range tm.agents {
		out = append(out, a.records...)
		if a.report != "" {
			out = append(out, toolRecord{label: "子 Agent「" + a.title + "」的报告", content: a.report})
		}
	}
	return out
}

// dispatched 返回这一轮一共派了几个子 Agent。
func (tm *team) dispatched() int {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return len(tm.agents)
}

// reports 返回每个子 Agent 的报告（到上限存进度时用）：交了的是报告，没交的是半截记录的说明。
func (tm *team) reports() []CheckpointReport {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	var out []CheckpointReport
	for _, a := range tm.agents {
		report := a.report
		if report == "" {
			why := agentStatusText[a.status]
			if a.errText != "" { // 是特意停掉的，还是到了上限、出错才没查完的，接着查的时候要分得清
				why += "：" + truncateRunes(ErrorSummary(a.errText), 120)
			}
			report = fmt.Sprintf("没交报告（%s；走了 %d 步，查到的结果在上面的查询里）", why, a.steps)
		}
		out = append(out, CheckpointReport{Title: a.title, Status: agentStatusText[a.status], Report: report})
	}
	return out
}

// summary 列出每个子 Agent 现在的状态（wait_agents 等到时间还没有新消息时给主管看）。
func (tm *team) summary() string {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	var lines []string
	for _, a := range tm.agents {
		lines = append(lines, fmt.Sprintf("%s「%s」：%s，走了 %d 步", a.id, a.title, agentStatusText[a.status], a.steps))
	}
	return strings.Join(lines, "\n")
}

// activity 推一条对话里的小字提示。
func (tm *team) activity(a event.Activity) {
	if tm.sink != nil {
		tm.sink(event.Event{Type: event.TypeActivity, Data: a})
	}
}

// firstNonEmptyText 返回第一个不为空的。
func firstNonEmptyText(list ...string) string {
	for _, s := range list {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// jsonText 把一个值写成 JSON 文字（工具结果用）。
func jsonText(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}
