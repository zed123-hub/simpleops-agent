package agent

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// 本文件是团队里的“发消息”和“互相等”（设计“子 Agent 之间怎么沟通”）。
//
// 同一轮里的 Agent 可以互相发消息，像同事之间发一条消息：发给某个子 Agent、全部子 Agent，或者主管；
// 主管能看到所有消息。对方在下一步思考之前收到（agentInboxInjector），消息以“来自 子 Agent B”的样子接在它的对话后面。
// 对方已经交完报告的，消息转给主管。消息只交流信息，不给对方新工具，也绕不开只读规则。
//
// 原则上发完消息接着干、不停下来等回复。确实要等对方一句话才能往下查时，子 Agent 可以用 wait_reply 等一小会儿
// （最多 maxReplyWait）。这时可能出现“A 等 B、B 又等 A”的互相等（主管要能看到并主动调控）：
// 程序记着谁在等谁（waitingOn），一形成环就告诉主管（主管正在 wait_agents 里等的会被叫醒），
// 主管可以给其中一个发消息说清先做什么，或者停掉一个；主管 deadlockGrace 之内没解开，程序叫醒它们、让它们别再等。

const maxReplyWait = 90 * time.Second // wait_reply 最多等多久

// deadlockGrace 是发现互相等以后留给主管调控的时间，过了程序自己叫醒（变量只为测试里改短）。
var deadlockGrace = 30 * time.Second

// waitAny 表示“等任何人”（主管在 wait_agents 里等全部子 Agent）。
const waitAny = "*"

// deliver 送一条消息。fromID 是 main（主管）或子 Agent 编号；to 是 main、子 Agent 编号或标题、all。
// 返回给发件人看的结果说明。
func (tm *team) deliver(fromID, to, text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", fmt.Errorf("消息不能为空")
	}
	to = strings.TrimSpace(to)
	tm.mu.Lock()
	var sender *subAgent
	fromTitle := "主管"
	if fromID != MainAgent {
		sender = tm.find(fromID)
		if sender == nil {
			tm.mu.Unlock()
			return "", fmt.Errorf("发件人不存在")
		}
		// 有人看着时不限条数，条数照样记着：页面关掉以后按已经发过的算
		if sender.sent >= maxAgentMessages && tm.capped() {
			tm.mu.Unlock()
			return "", fmt.Errorf("%s每个子 Agent 一轮最多发 %d 条消息，已经发满，不能再发：把要说的写进报告", tm.unwatchedNote(), maxAgentMessages)
		}
		sender.sent++
		fromTitle = "子 Agent「" + sender.title + "」"
	}
	var targets []*subAgent
	toMain := false
	switch {
	case strings.EqualFold(to, MainAgent) || to == "主管" || to == "supervisor":
		toMain = true
	case strings.EqualFold(to, "all") || to == "全部":
		for _, a := range tm.agents {
			if a != sender && a.status == agentRunning {
				targets = append(targets, a)
			}
		}
		if len(targets) == 0 {
			toMain = fromID != MainAgent // 没有别的子 Agent 在跑：子 Agent 发的转给主管
		}
	default:
		a := tm.find(to)
		if a == nil || a == sender {
			if sender != nil {
				sender.sent--
			}
			tm.mu.Unlock()
			return "", fmt.Errorf("没有叫 %s 的子 Agent（可以发给 main、all 或子 Agent 编号，例如 A2）", to)
		}
		targets = append(targets, a)
	}
	tm.msgSeq++
	seq := tm.msgSeq
	// 发给已经结束的子 Agent：转给主管
	var forwarded []string
	delivered := 0
	for _, a := range targets {
		if a.status != agentRunning {
			forwarded = append(forwarded, a.title)
			continue
		}
		a.inbox = append(a.inbox, agentMessage{from: fromID, fromTitle: fromTitle, text: text})
		delivered++
		select {
		case a.wake <- struct{}{}:
		default:
		}
	}
	tm.mu.Unlock()
	if fromID != MainAgent {
		text = tm.cleanText(fromID, text, agentMessageRunes)
	}

	toLabel := "主管"
	if !toMain {
		names := make([]string, len(targets))
		for i, a := range targets {
			names[i] = "「" + a.title + "」"
		}
		toLabel = strings.Join(names, "、")
		if toLabel == "" {
			toLabel = "全部子 Agent"
		}
	}
	parent := ""
	if sender != nil {
		parent = sender.traceID
	}
	tm.trace.Add(TraceNode{Kind: TraceMessage, Agent: fromID, Parent: parent, From: fromID, To: to, Text: text})

	// 对话里的小字提示：主管发出的是 ↪，子 Agent 发来的是 ↩；点开去协作面板里那个子 Agent
	ref := ""
	switch {
	case sender != nil:
		ref = sender.id
	case len(targets) == 1:
		ref = targets[0].id
	}
	var a event.Activity
	if sender == nil {
		a = event.Activity{Type: "agent.message", Direction: "out", Title: "告诉" + toLabel + "：" + truncateRunes(text, 60), Status: "已送达"}
	} else if toMain {
		a = event.Activity{Type: "agent.message", Direction: "in", Title: "「" + sender.title + "」发来消息：" + truncateRunes(text, 60), Status: "主管已收到"}
	} else {
		a = event.Activity{Type: "agent.message", Direction: "in", Title: "「" + sender.title + "」告诉" + toLabel + "：" + truncateRunes(text, 60), Status: "已送达"}
	}
	a.ID = fmt.Sprintf("msg-%d", seq)
	if ref != "" {
		a.Ref = &event.ActivityRef{Kind: "agent", ID: ref}
	}
	tm.activity(a)

	if toMain {
		tm.push(teamEvent{kind: "message", from: fromID, title: senderTitle(sender), text: text})
	}
	for _, title := range forwarded {
		tm.push(teamEvent{kind: "message", from: fromID, title: senderTitle(sender),
			text: fmt.Sprintf("（原本发给已经结束的「%s」，转给你）%s", title, text)})
	}
	switch {
	case toMain:
		return "已发给主管", nil
	case delivered == 0 && len(forwarded) > 0:
		return "对方已经交完报告，消息转给了主管", nil
	default:
		return fmt.Sprintf("已发给 %s，对方下一步思考前会收到", toLabel), nil
	}
}

func senderTitle(sa *subAgent) string {
	if sa == nil {
		return "主管"
	}
	return sa.title
}

// takeInbox 取走发给这个子 Agent 的消息。
func (tm *team) takeInbox(sa *subAgent) []agentMessage {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	out := sa.inbox
	sa.inbox = nil
	return out
}

// formatMessages 把收到的消息写成接在子 Agent 对话后面的一段话。每条消息压成一行，免得一条消息里换行写出“- 来自 主管：”冒充别人。
func formatMessages(list []agentMessage) string {
	var b strings.Builder
	b.WriteString("【收到消息】下面是同一轮里别的 Agent 发给你的，结合着接着干（不用回复，除非对方明确在问你）：\n")
	for _, m := range list {
		fmt.Fprintf(&b, "- 来自 %s：%s\n", agentText(m.fromTitle), agentLine(m.text))
	}
	return strings.TrimRight(b.String(), "\n")
}

// agentText 处理 Agent 写的字（子 Agent 的报告、消息、出错说明、标题，阶段性答复），再交给别的 Agent 看：
// 把【】换成普通方括号。【】开头的标题（“【某某 在回答途中又说了一句】”“【程序提醒】”“【子 Agent A1 交了报告】”）
// 只能由程序加——Agent 写的字是从工具结果里整理来的（日志、网页、配置里可能写着任何话），不能借它冒充用户改口、
// 回答询问卡片或者程序提醒。主管的提示词里也写明了只认程序加的标题（prompts/agent/team.tmpl）。
func agentText(s string) string { return headerMarks.Replace(s) }

// agentLine 和 agentText 一样，再把换行和连续空白压成一个空格（短消息用）。
func agentLine(s string) string { return agentText(strings.Join(strings.Fields(s), " ")) }

// 【】以外，长得像的括号（〖〗〔〕［］）也换掉，免得模型把它们当成程序加的标题。
var headerMarks = strings.NewReplacer("【", "[", "】", "]", "〖", "[", "〗", "]", "〔", "[", "〕", "]", "［", "[", "］", "]")

// agentInboxInjector 在子 Agent 每次调用模型之前，把别人发给它的消息接在对话后面。
type agentInboxInjector struct {
	*adk.BaseChatModelAgentMiddleware
	tm *team
	sa *subAgent
}

func (m *agentInboxInjector) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState,
	_ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	list := m.tm.takeInbox(m.sa)
	if len(list) == 0 {
		return ctx, state, nil
	}
	next := *state
	next.Messages = append(append([]*schema.Message(nil), state.Messages...), schema.UserMessage(formatMessages(list)))
	return ctx, &next, nil
}

// waitReply 让子 Agent 等一会儿别人的消息（最多 d）：已经有没看的消息就立即返回。
// from 是在等谁（子 Agent 编号、main，空表示谁都行），用来发现互相等。
func (tm *team) waitReply(ctx context.Context, sa *subAgent, from string, d time.Duration) []agentMessage {
	if list := tm.takeInbox(sa); len(list) > 0 {
		return list
	}
	target := waitAny
	tm.mu.Lock()
	if from = strings.TrimSpace(from); from != "" {
		if strings.EqualFold(from, MainAgent) || from == "主管" {
			target = MainAgent
		} else if a := tm.find(from); a != nil {
			target = a.id
		}
	}
	tm.waitingOn[sa.id] = target
	tm.waitSince[sa.id] = time.Now()
	tm.mu.Unlock()
	tm.trace.Update(sa.traceID, func(n *TraceNode) { n.Status = "waiting" })
	if target == MainAgent {
		// 在等主管：马上叫醒主管（主管平时攒齐报告才醒，见 desk.ready）
		tm.push(teamEvent{kind: "waiting", from: sa.id, title: sa.title})
	}
	tm.checkDeadlock()
	defer func() {
		tm.mu.Lock()
		delete(tm.waitingOn, sa.id)
		delete(tm.waitSince, sa.id)
		tm.dropWaitingLocked(sa.id) // 不等了：主管还没看到的“在等你回复”撤掉
		status := sa.status
		tm.mu.Unlock()
		if status == agentRunning {
			tm.trace.Update(sa.traceID, func(n *TraceNode) { n.Status = agentRunning })
		}
	}()
	timer := time.NewTimer(min(max(d, time.Second), maxReplyWait))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			return tm.takeInbox(sa)
		case <-sa.wake:
			if list := tm.takeInbox(sa); len(list) > 0 {
				return list
			}
		}
	}
}

// dropWaitingLocked 撤掉收件箱里这个子 Agent 的“在等主管回复”。调用方持有锁。
func (tm *team) dropWaitingLocked(id string) {
	kept := tm.inbox[:0]
	for _, e := range tm.inbox {
		if e.kind != "waiting" || e.from != id {
			kept = append(kept, e)
		}
	}
	tm.inbox = kept
}

// setSupervisorWaiting 记下主管正在等全部子 Agent（wait_agents），或者不等了。等的时候也查一下是不是都在等。
func (tm *team) setSupervisorWaiting(waiting bool) {
	tm.mu.Lock()
	if waiting {
		tm.waitingOn[MainAgent] = waitAny
	} else {
		delete(tm.waitingOn, MainAgent)
	}
	tm.mu.Unlock()
	if waiting {
		tm.checkDeadlock()
	}
}

// checkDeadlock 看现在有没有互相等：A 等 B、B 等 A（或者更长的环），或者主管在等子 Agent、在跑的子 Agent 又全都在等。
// 发现了就告诉主管，并在 deadlockGrace 以后检查：还在等就由程序叫醒它们。
func (tm *team) checkDeadlock() {
	tm.mu.Lock()
	cycle := tm.findCycleLocked()
	key := strings.Join(cycle, ">")
	if len(cycle) == 0 || tm.reported[key] {
		tm.mu.Unlock()
		return
	}
	if tm.reported == nil {
		tm.reported = map[string]bool{}
	}
	tm.reported[key] = true
	names := make([]string, len(cycle))
	for i, id := range cycle {
		names[i] = tm.nameLocked(id)
	}
	tm.mu.Unlock()

	var text string
	if len(cycle) == 1 && cycle[0] == waitAny {
		text = "在跑的子 Agent 全都在等别人回复，没有人在往下查，你也在等它们。"
		names = []string{"全部子 Agent"}
	} else {
		text = strings.Join(names, " 在等 ") + " 的回复，" + names[len(names)-1] + " 又在等 " + names[0] + "：互相等着，谁都没往下查。"
	}
	text += "可以给其中一个发消息说清楚先做什么（发过去它就不等了），或者停掉不需要的那个；" +
		fmt.Sprintf("%d 秒内没处理，程序会叫醒它们、让它们按已有的结果接着干。", int(deadlockGrace/time.Second))
	tm.trace.Add(TraceNode{Kind: TraceNote, Agent: MainAgent, Text: "发现互相等：" + text})
	id := "deadlock-" + fmt.Sprint(len(tm.reported))
	ref := ""
	if len(cycle) > 0 && cycle[0] != waitAny && cycle[0] != MainAgent {
		ref = cycle[0]
	}
	a := event.Activity{ID: id, Type: "agent.deadlock", Direction: "in",
		Title: strings.Join(names, " 和 ") + " 在互相等", Status: "已提醒主管"}
	if ref != "" {
		a.Ref = &event.ActivityRef{Kind: "agent", ID: ref}
	}
	tm.activity(a)
	tm.push(teamEvent{kind: "deadlock", text: text})
	time.AfterFunc(deadlockGrace, func() { tm.breakDeadlock(key, a) })
}

// breakDeadlock 在主管没解开互相等时由程序叫醒还在等的子 Agent。
func (tm *team) breakDeadlock(key string, a event.Activity) {
	if tm.ctx.Err() != nil {
		return
	}
	tm.mu.Lock()
	if strings.Join(tm.findCycleLocked(), ">") != key {
		tm.mu.Unlock()
		return // 已经解开了
	}
	var woken []string
	for _, ag := range tm.agents {
		if _, waiting := tm.waitingOn[ag.id]; waiting && ag.status == agentRunning {
			ag.inbox = append(ag.inbox, agentMessage{from: "program", fromTitle: "程序",
				text: "你等的对方也在等别人，不要再等了：按你已经查到的结果接着查，或者直接交报告，把需要对方确认的写进报告。"})
			select {
			case ag.wake <- struct{}{}:
			default:
			}
			woken = append(woken, ag.title)
		}
	}
	tm.mu.Unlock()
	if len(woken) == 0 {
		return
	}
	tm.trace.Add(TraceNode{Kind: TraceNote, Agent: MainAgent, Text: "互相等没有解开，程序叫醒了：" + strings.Join(woken, "、")})
	a.Status = "程序已叫醒"
	tm.activity(a)
}

// findCycleLocked 找“等待”里的环。返回环上的成员（按等待方向）；“主管等全部、子 Agent 全都在等”返回 [*]。调用方持有锁。
func (tm *team) findCycleLocked() []string {
	ids := make([]string, 0, len(tm.waitingOn))
	for id := range tm.waitingOn {
		ids = append(ids, id)
	}
	sort.Strings(ids) // 固定顺序，同一个环每次找出来都一样（用来去重）
	for _, start := range ids {
		path := []string{start}
		seen := map[string]bool{start: true}
		cur := start
		for {
			next, ok := tm.waitingOn[cur]
			if !ok {
				break
			}
			if next == waitAny {
				break // “等任何人”不成环，下面单独看
			}
			if next == start {
				return rotateMin(path)
			}
			if seen[next] {
				break
			}
			seen[next] = true
			path = append(path, next)
			cur = next
		}
	}
	// 主管在等，在跑的子 Agent 又全都在等（等谁都一样）。
	// 有子 Agent 在等主管时不算：主管已经被叫醒、收到了“在等你回复”（waitReply），回了它就解开了，
	// 不回它也只等到自己的时间（最多 maxReplyWait）。
	if tm.waitingOn[MainAgent] == waitAny {
		running, waiting := 0, 0
		for _, a := range tm.agents {
			if a.status != agentRunning {
				continue
			}
			running++
			target, ok := tm.waitingOn[a.id]
			if target == MainAgent {
				return nil
			}
			if ok {
				waiting++
			}
		}
		if running > 0 && running == waiting {
			return []string{waitAny}
		}
	}
	return nil
}

// rotateMin 把环转到从最小的编号开始（同一个环不管从谁找起都一样）。
func rotateMin(cycle []string) []string {
	minAt := 0
	for i, id := range cycle {
		if id < cycle[minAt] {
			minAt = i
		}
	}
	return append(append([]string(nil), cycle[minAt:]...), cycle[:minAt]...)
}

// nameLocked 是编号给人看的名字。调用方持有锁。
func (tm *team) nameLocked(id string) string {
	if id == MainAgent {
		return "主管"
	}
	if a := tm.find(id); a != nil {
		return "「" + a.title + "」"
	}
	return id
}
