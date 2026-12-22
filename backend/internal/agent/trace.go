package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/sensitive"
)

// 本文件是“运行记录”（设计第 0 步）：每轮回答记一棵“谁做了什么”的树，用来看清模型和 Agent 在哪里会出错。
//
//	主管（本轮的 Agent）
//	  ├ 模型调用：哪个模型、提示词版本、输入输出 token、耗时、思考过程
//	  ├ 工具调用：工具名、参数、结果长度、登记了哪些证据、最后被答复引用了哪些
//	  ├ 子 Agent「查 db01 磁盘和 IO」（派活内容、状态、报告）
//	  │    ├ 模型调用、工具调用……
//	  │    └ 发出和收到的消息
//	  ├ 人的插话、询问卡片、计划
//	  └ 复核员
//
// 记录边跑边推给页面（SSE 事件 trace，右侧“协作”面板据此实时显示每个子 Agent 的过程），
// 答完由对话服务存进 run_traces 表（chat/traces.go），默认留 30 天，页面上“运行记录”能展开回看。
// 只记，不影响回答：记录出错、记录器为 nil 都不会让回答失败。

// TraceKind 是运行记录里一个节点的种类。
type TraceKind string

const (
	TraceAgent     TraceKind = "agent"     // 一个 Agent：主管、子 Agent、复核员
	TraceModel     TraceKind = "model"     // 一次模型调用
	TraceTool      TraceKind = "tool"      // 一次工具调用
	TraceMessage   TraceKind = "message"   // Agent 之间的一条消息
	TraceInterject TraceKind = "interject" // 人在回答途中说的一句话
	TraceCard      TraceKind = "card"      // 主管发给人的询问卡片
	TracePlan      TraceKind = "plan"      // 主管列的计划
	TraceNote      TraceKind = "note"      // 程序做的事：拦下派活、发现互相等、到了上限……
)

// 节点所属的 Agent。子 Agent 按派出的顺序叫 A1、A2……
const (
	MainAgent   = "main"   // 主管 Agent（只有一个 Agent 时就是它）
	ReviewAgent = "review" // 复核员
)

// Agent 的角色（TraceAgent 节点的 Role）。
const (
	RoleSupervisor = "supervisor"
	RoleSubAgent   = "sub_agent"
	RoleReviewer   = "reviewer"
)

// 运行记录里长文字最多留多少字：够人看明白，又不让一轮的记录太大。
const (
	traceTextRunes      = 2000
	traceReasoningRunes = 4000
	traceArgumentRunes  = 1000
)

// TraceNode 是运行记录里的一个节点。不同种类用到的字段不同，没用到的留空。
type TraceNode struct {
	ID     string    `json:"id"`
	Parent string    `json:"parent,omitempty"` // 上一级节点（模型调用、工具调用挂在所属 Agent 下面）
	Kind   TraceKind `json:"kind"`
	// Agent 是这个节点属于哪个 Agent：main（主管）、A1、A2……、review（复核员）。
	Agent  string `json:"agent"`
	Role   string `json:"role,omitempty"`   // Agent 节点：supervisor / sub_agent / reviewer
	Title  string `json:"title,omitempty"`  // Agent 节点是“按活起的标题”，工具节点是工具的中文名
	Status string `json:"status,omitempty"` // 见各处说明，例如 Agent 的 queued / running / done / error / stopped
	// 模型调用
	Model         string `json:"model,omitempty"`
	PromptVersion string `json:"prompt_version,omitempty"` // 系统提示词的指纹，提示词改了就变
	InputTokens   int    `json:"input_tokens,omitempty"`
	OutputTokens  int    `json:"output_tokens,omitempty"`
	CachedTokens  int    `json:"cached_tokens,omitempty"` // 输入里厂商从提示词缓存读的部分（厂商不报时为 0）
	Reasoning     string `json:"reasoning,omitempty"`     // 模型返回的思考过程（截断）；不返回思考的模型为空
	// 时间：相对这一轮开始的毫秒数
	StartMS    int64 `json:"start_ms"`
	DurationMS int64 `json:"duration_ms,omitempty"`
	// 工具调用
	Tool        string   `json:"tool,omitempty"`
	CallID      string   `json:"call_id,omitempty"`
	Arguments   string   `json:"arguments,omitempty"`
	ResultChars int      `json:"result_chars,omitempty"`
	Evidence    []string `json:"evidence,omitempty"` // 这次登记的证据编号
	Cited       []string `json:"cited,omitempty"`    // 其中被最终答复引用的（答完才填）
	// 消息：谁发给谁（main / A1 / all / user）
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// Text 是正文：消息、插话、派活内容、工具结果摘要、程序说明（截断）
	Text string `json:"text,omitempty"`
	// Agent 节点交的报告，和出错、被停掉的原因（截断；完整的报告在 AgentSnapshot 里）
	Report string `json:"report,omitempty"`
	Error  string `json:"error,omitempty"`
	// Tokens 是 Agent 节点到目前为止用掉的 token，Steps 是走了几步（调了几次工具）
	Tokens int `json:"tokens,omitempty"`
	Steps  int `json:"steps,omitempty"`
	// RestartOf 是 Agent 节点重启的哪个子 Agent（restart.go），例如 "m42/A1"；不是重启的为空。
	RestartOf string `json:"restart_of,omitempty"`
}

// Trace 是一轮回答的运行记录。并发安全：主管和几个子 Agent 同时往里记。
type Trace struct {
	mu    sync.Mutex
	start time.Time
	nodes []TraceNode
	index map[string]int
	seq   int
	sink  event.Sink // 每加一个、改一个节点都推给页面；为 nil 不推
}

// NewTrace 新建运行记录，sink 收到每个新增、更新的节点（推给页面）。
func NewTrace(sink event.Sink) *Trace {
	return &Trace{start: time.Now(), index: map[string]int{}, sink: sink}
}

// SetSink 换推送目标（对话服务建好回合以后才有 sink）。
func (t *Trace) SetSink(sink event.Sink) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.sink = sink
	t.mu.Unlock()
}

// Add 加一个节点，返回它的编号。t 为 nil 时什么都不做、返回空。
func (t *Trace) Add(n TraceNode) string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	t.seq++
	n.ID = fmt.Sprintf("n%d", t.seq)
	if n.StartMS == 0 {
		n.StartMS = time.Since(t.start).Milliseconds()
	}
	cleanNode(&n)
	t.index[n.ID] = len(t.nodes)
	t.nodes = append(t.nodes, n)
	sink, copied := t.sink, n
	t.mu.Unlock()
	if sink != nil {
		sink(event.Event{Type: event.TypeTrace, Data: copied})
	}
	return n.ID
}

// Update 改一个节点（按编号），改完推给页面。编号不存在时什么都不做。
func (t *Trace) Update(id string, change func(*TraceNode)) {
	if t == nil || id == "" {
		return
	}
	t.mu.Lock()
	i, ok := t.index[id]
	if !ok {
		t.mu.Unlock()
		return
	}
	change(&t.nodes[i])
	cleanNode(&t.nodes[i])
	sink, copied := t.sink, t.nodes[i]
	t.mu.Unlock()
	if sink != nil {
		sink(event.Event{Type: event.TypeTrace, Data: copied})
	}
}

// cleanNode 截短节点里的长字段，并给密码、令牌、私钥这类机密打码再存、再推给页面：
// 模型的思考和参数里可能抄了工具输出或用户贴的东西，运行记录要保留 30 天，不能把机密原样留下。
func cleanNode(n *TraceNode) {
	n.Text, _ = sensitive.MaskSecrets(truncateRunes(n.Text, traceTextRunes))
	n.Reasoning, _ = sensitive.MaskSecrets(truncateRunes(n.Reasoning, traceReasoningRunes))
	n.Arguments, _ = sensitive.MaskSecrets(truncateRunes(n.Arguments, traceArgumentRunes))
	// 子 Agent 的报告、出错原因、标题也可能抄了用户插话里自己打的密码
	n.Report, _ = sensitive.MaskSecrets(n.Report)
	n.Error, _ = sensitive.MaskSecrets(n.Error)
	n.Title, _ = sensitive.MaskSecrets(n.Title)
}

// Elapsed 是从这一轮开始到现在的毫秒数（算节点耗时用）。
func (t *Trace) Elapsed() int64 {
	if t == nil {
		return 0
	}
	return time.Since(t.start).Milliseconds()
}

// Nodes 返回全部节点（副本）。
func (t *Trace) Nodes() []TraceNode {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]TraceNode(nil), t.nodes...)
}

// Finish 在答完、来源整理好以后调用，返回整理好的全部节点。给的是副本，记录本身不动，调几次结果都一样：
//   - 工具节点登记的证据编号换成整理后的（renumbered：旧编号 → 新编号），按最终答复引用的编号填 Cited；
//   - Agent 写的字（派活、报告、消息、计划……）里的编号用 recite 换，和来源对得上（evidence.RewriteNotes）。
//
// 查询工具的参数和结果、人说的话、模型的思考过程照原样留着：那是当时的原文，里面的 [E1] 不一定是证据编号。
func (t *Trace) Finish(renumbered map[string]string, cited map[string]bool, recite func(string) string) []TraceNode {
	nodes := t.Nodes()
	for i := range nodes {
		n := &nodes[i]
		if n.writtenByAgent() {
			n.Title, n.Text, n.Report = recite(n.Title), recite(n.Text), recite(n.Report)
			if n.Kind == TraceTool { // 派活、发消息这些工具，参数就是写的内容
				n.Arguments = recite(n.Arguments)
			}
		}
		if len(n.Evidence) == 0 {
			continue
		}
		ids := make([]string, 0, len(n.Evidence))
		n.Cited = nil
		for _, id := range n.Evidence {
			if now, ok := renumbered[id]; ok {
				id = now
			} else if renumbered != nil {
				continue // 整理来源时去掉了（没用上的沿用资料）
			}
			ids = append(ids, id)
			if cited[id] {
				n.Cited = append(n.Cited, id)
			}
		}
		n.Evidence = ids
	}
	return nodes
}

// writtenByAgent 判断节点的正文是不是 Agent（或程序替它）写的。
func (n *TraceNode) writtenByAgent() bool {
	switch n.Kind {
	case TraceTool:
		return isTeamTool(n.Tool)
	case TraceInterject:
		return false
	case TraceMessage:
		return n.From != "user"
	}
	return true
}

// promptVersion 是系统提示词的指纹（前 8 位十六进制）：运行记录里记下它，对比实验时能分清用的是哪一版提示词。
func promptVersion(instruction string) string {
	sum := sha256.Sum256([]byte(instruction))
	return hex.EncodeToString(sum[:4])
}
