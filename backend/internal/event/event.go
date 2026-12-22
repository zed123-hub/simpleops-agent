// Package event 定义一轮对话过程中推送给前端的“进度事件”。
//
// 前端通过 SSE（Server-Sent Events）一条条收到这些事件，就能实时显示：
// Agent 正在调用哪个工具、拿到了哪条证据、答复写到哪里了。
//
// 一轮对话的事件顺序大致是：
//
//	[queued*] → started → (tool_start → tool_end)* → answer_delta* → done
//
// 全局同时回答的数量满了时先发 queued（排队位置变了就再发一次）；模型被限流、输出中断、自动重试时发 retrying；
// 思考型模型开始思考时发 thinking，想完（开始写答复或决定调用工具）时发 thinking_done，每次调用模型各最多一次；
// 中途出错会发 error。本地模型跑得久、用得多时发一次 notice（只提醒，不打断）。
// 记忆压缩、记住了一条、子 Agent 派活这类“过程里发生的事”发 activity，页面在正文里画一行小字提示（见 Activity）。
package event

import (
	"encoding/json"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// Type 是事件类型。
type Type string

const (
	TypeQueued       Type = "queued"        // 在排队，带前面还有几个
	TypeStarted      Type = "started"       // 本轮开始
	TypeToolStart    Type = "tool_start"    // 开始调用一个工具
	TypeToolEnd      Type = "tool_end"      // 工具调用结束
	TypeAnswerDelta  Type = "answer_delta"  // 答复的一小段文字（逐字输出）
	TypeDraftReset   Type = "draft_reset"   // 刚才输出的文字只是中间想法，前端应清空草稿
	TypeDone         Type = "done"          // 本轮结束，带最终答复和来源
	TypeError        Type = "error"         // 出错
	TypeRetrying     Type = "retrying"      // 模型繁忙（例如 HTTP 429 限流）或输出中断，等一会儿自动重试
	TypeThinking     Type = "thinking"      // 模型开始输出思考过程（不显示内容），页面显示“模型正在思考 N 秒”
	TypeThinkingDone Type = "thinking_done" // 这次调用的思考结束，带思考了多久，页面累加后显示“思考了 N 秒”
	TypeNotice       Type = "notice"        // 给人看的提醒（本地模型跑得久、用得多），不打断回答
	TypeActivity     Type = "activity"      // 一行小字提示（新的一行，或者按 ID 更新已有的一行），数据是 Activity
	// TypeTrace 是运行记录的一个节点新增或更新（agent.TraceNode）：右侧“协作”面板据此实时显示子 Agent 在做什么。
	TypeTrace Type = "trace"
	// TypeInterjection 是有人在回答途中又说了一句（补充、改口、打字回答询问卡片），已经存成一条消息。
	TypeInterjection Type = "interjection"
)

// Event 是一条事件。Data 的具体类型由 Type 决定，见下面各个结构。
type Event struct {
	Type Type `json:"type"`
	Data any  `json:"data"`
	// At 是事件发生的时间（进行中的回答登记事件时记下，见 chat/turns.go），不发给页面。
	At time.Time `json:"-"`
	// AgoMS 是补发时这条事件已经过去了多久（毫秒）。重新打开页面时，后端从头补发进度，
	// 页面按它把“等待模型回应 / 模型正在思考 N 秒”接着原来的时间算，不从 0 重来。实时推送的为 0。
	// SSE 发送时并进 data 里的 ago_ms（httpapi/sse.go）。
	AgoMS int64 `json:"-"`
}

// Sink 是接收事件的函数。HTTP 层传入一个把事件写进 SSE 的函数。
type Sink func(Event)

// Queued 是 queued 事件的数据。
type Queued struct {
	Position int `json:"position"` // 前面还有几个回答（从 1 开始）；0 表示不用排了（卡片回答后重新排队、又轮到了）
}

// Started 是 started 事件的数据。
type Started struct {
	ConversationID uint   `json:"conversation_id"`
	Model          string `json:"model"`              // 本轮用的模型（显示名）
	ModelID        uint   `json:"model_id,omitempty"` // 模型配置编号
	AskedBy        string `json:"asked_by,omitempty"` // 谁问的
}

// Notice 是 notice 事件的数据。
type Notice struct {
	Text string `json:"text"`
}

// Retrying 是 retrying 事件的数据。
type Retrying struct {
	Attempt     int    `json:"attempt"`      // 第几次重试
	WaitSeconds int    `json:"wait_seconds"` // 等几秒再试
	Reason      string `json:"reason"`       // 原因，例如“模型服务限流（HTTP 429）”
}

// ToolStart 是 tool_start 事件的数据。
type ToolStart struct {
	CallID    string `json:"call_id"`
	Tool      string `json:"tool"`       // 工具名，例如 query_prometheus
	ToolLabel string `json:"tool_label"` // 中文名，例如“查询 Prometheus”
	Arguments string `json:"arguments"`  // 模型给出的参数（JSON 文本）
}

// ToolEnd 是 tool_end 事件的数据。
type ToolEnd struct {
	CallID      string   `json:"call_id"`
	Tool        string   `json:"tool"`
	ToolLabel   string   `json:"tool_label"`
	EvidenceIDs []string `json:"evidence_ids"` // 这次调用产生的证据编号
	Status      string   `json:"status"`       // 工具汇报的状态：ok / empty / error / denied
	Summary     string   `json:"summary"`
}

// ThinkingDone 是 thinking_done 事件的数据。
type ThinkingDone struct {
	// DurationMS 是这次调用思考了多久（毫秒）：从开始读这次输出算起（和页面上“模型正在思考 N 秒”的计时一致），
	// 到出第一个字、开始写工具调用，或者输出结束、中断为止。
	DurationMS int64 `json:"duration_ms"`
}

// AnswerDelta 是 answer_delta 事件的数据。
type AnswerDelta struct {
	Text string `json:"text"`
}

// Done 是 done 事件的数据：最终答复 + 程序生成的来源。
type Done struct {
	MessageID uint                  `json:"message_id"`
	Content   string                `json:"content"`
	Sources   evidence.SourceReport `json:"sources"`
	Stopped   bool                  `json:"stopped,omitempty"` // 被停止了（有人点了停止，或服务重启）
	Error     string                `json:"error,omitempty"`   // 本轮出错的原因
	// 本轮用的模型和消耗的 token，页面显示在答复下面，并累加到会话底部的总用量里。
	Model        string `json:"model"`
	ModelID      uint   `json:"model_id,omitempty"`
	InputTokens  int    `json:"input_tokens"`
	OutputTokens int    `json:"output_tokens"`
	// Calls 是本轮调用了几次模型（任务运行记录里的“轮数”用它）。
	Calls int `json:"calls,omitempty"`
	// ThinkingMS 是本轮模型一共思考了多久（毫秒，没有思考过程时为 0），页面显示“思考了 N 秒”。
	ThinkingMS int64 `json:"thinking_ms,omitempty"`
	// Renumbered 是答完整理来源时编号的变化（旧编号 → 新编号，见 evidence/renumber.go）。Content、Sources 已经是新编号；
	// 页面用它把回答过程中显示的步骤编号换掉。没有变化时不带。
	Renumbered map[string]string `json:"renumbered,omitempty"`
	// Resumable 表示这条阶段性答复存了进度（到上限停下的），页面上显示“接着查”。
	Resumable bool `json:"resumable,omitempty"`
}

// Interjection 是 interjection 事件的数据：回答途中有人又说了一句。
type Interjection struct {
	MessageID uint   `json:"message_id"`
	Content   string `json:"content"`
	AskedBy   string `json:"asked_by,omitempty"`
	// CardID 不为空表示这句话是在回答某张询问卡片（点了选项，或者卡片还在等时直接打字）。
	CardID string `json:"card_id,omitempty"`
}

// Error 是 error 事件的数据。
type Error struct {
	Message string `json:"message"`
}

// Activity 是 activity 事件的数据：回答过程里发生的一件事，页面在正文里画成一行小字提示
// （小一号、浅色，“↪ 动作 + 对象 · 状态”，整行可点，点开在右侧面板看详情）。
//
// 同一个 ID 再发一次就是更新那一行（通常是 Status 变了）。进行中的回答把它们按 ID 合并，
// 答完随答复存进 messages.activities，刷新页面后从消息里读回来（见 chat/turns.go）。
//
// Type 用“领域.动作”命名，例如 memory.compact（压缩了前面的对话）、memory.write（记住了一条）、
// memory.recall（用到了项目记忆）、memory.consolidated（昨晚整理了记忆）、agent.dispatch（派活给子 Agent）。
// 页面不认识的 Type 也照样显示 Title 和 Status；程序不做白名单。
type Activity struct {
	ID string `json:"id"`
	// Type 是这件事的种类，见上。
	Type string `json:"type"`
	// Direction 是方向：out（主管或程序发出的动作，页面画 ↪）、in（收到的回应，页面画 ↩）。
	Direction string `json:"direction"`
	// Title 是“动作 + 对象”，例如“记住了：db01 的备份每天 02:30 跑”。
	Title string `json:"title"`
	// Status 是简短的状态，例如“已生效”“今晚整理”“已撤销”。页面原样显示。
	Status string `json:"status,omitempty"`
	// Ref 是点开以后看什么：Kind 决定右侧面板打开哪个页签（memory、agent……），ID 是那一页里的对象。没有时这一行不可点。
	Ref *ActivityRef `json:"ref,omitempty"`
	// Pos 是这一行插在正文的什么位置：出现时答复已经写了多少个字（按 Unicode 字符数），页面插在这之后最近的段落分界处
	// （正在写的那一段写完的地方，不把一段话、列表或代码块切开）。
	// 进行中的回答由程序按当时已经输出的正文填，发事件时不用填；想放在正文最前面填 PosStart。
	Pos int `json:"pos"`
	// Data 是各种类自己的附加数据（例如询问卡片的问题和选项），程序原样存、原样发，页面按 Type 解读。
	Data json.RawMessage `json:"data,omitempty"`
}

// PosStart 放在 Activity.Pos 里表示“放在正文最前面”（不管当时已经写了多少字）。
const PosStart = -1

// ActivityRef 是一行小字提示点开以后看的对象。
type ActivityRef struct {
	// Kind 是对象的种类，决定右侧面板打开哪个页签：memory（项目记忆）、agent（子 Agent）……
	Kind string `json:"kind"`
	// ID 是对象在那个页签里的编号（例如记忆的编号、子 Agent 的编号），格式由各页签自己定。
	ID string `json:"id"`
}

// Direction 的取值。
const (
	DirectionOut = "out" // 主管或程序发出的动作（↪）
	DirectionIn  = "in"  // 收到的回应（↩）
)

// MergeActivity 把一条 activity 合并进列表：ID 已经有了就更新那一条（Pos 留第一次的，Data 没带就留原来的），没有就加在后面。
// 进行中的回答和答完以后改某一行（例如撤销一条记忆）都用它，返回合并后的列表。
func MergeActivity(list []Activity, a Activity) []Activity {
	for i := range list {
		if list[i].ID != a.ID {
			continue
		}
		a.Pos = list[i].Pos
		if len(a.Data) == 0 {
			a.Data = list[i].Data
		}
		if a.Ref == nil {
			a.Ref = list[i].Ref
		}
		list[i] = a
		return list
	}
	return append(list, a)
}
