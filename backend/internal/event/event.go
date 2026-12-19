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
package event

import "github.com/zed123-hub/simpleops-agent/internal/evidence"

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
)

// Event 是一条事件。Data 的具体类型由 Type 决定，见下面各个结构。
type Event struct {
	Type Type `json:"type"`
	Data any  `json:"data"`
}

// Sink 是接收事件的函数。HTTP 层传入一个把事件写进 SSE 的函数。
type Sink func(Event)

// Queued 是 queued 事件的数据。
type Queued struct {
	Position int `json:"position"` // 前面还有几个回答（从 1 开始）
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
}

// Error 是 error 事件的数据。
type Error struct {
	Message string `json:"message"`
}
