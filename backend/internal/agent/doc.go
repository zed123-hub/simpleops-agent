// Package agent 用 Eino ADK 驱动“大模型 + 工具”的一轮对话。
//
// 一轮对话里发生的事情（ReAct 循环）：
//
//	用户问题 → 模型思考 → 需要数据？──是──→ 调用工具 → 拿到结果（含证据编号）→ 模型继续思考 …
//	                         └──否──→ 写出最终答复
//
// 本包只负责“跑完这个循环并汇报进度”，不负责保存会话（chat 包）、
// 不负责连接外部系统（connector 包）、也不负责生成来源（evidence 包）。
package agent

import (
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// ModelSource 提供可用的模型。网页上可以配置多个模型、随时增删（见 llm 包），
// 每个会话可以选自己的模型，所以 Runner 不固定持有某个模型，而是每轮对话开始时取一次。
type ModelSource interface {
	// Pick 返回指定 ID 的模型。id 为 0、或那个模型已被删除、暂时用不了时，返回默认模型。
	Pick(id uint) ModelChoice
}

// ModelChoice 是本轮选定的模型。
type ModelChoice struct {
	// ID 是模型配置的编号；0 表示不是网页上配置的（例如配置文件兜底、测试里的固定模型）。
	ID uint
	// Name 是页面上显示的名字：自定义名称，或“厂商 · 版本”。
	Name string
	// Provider 和 Version 是厂商名和调用接口时的模型名，用量统计按“厂商 · 版本”汇总。
	Provider string
	Version  string
	Model    model.ToolCallingChatModel
	// ContextWindow 是模型服务的上下文长度（token），0 表示不知道（当作足够长）。
	// 本地开源模型常常只有 8k～32k：对话服务和 Runner 据此缩小“最近原话”和“工具结果”的预算（见 BudgetFor）。
	ContextWindow int
	// Local 为 true 表示本地开源模型（Ollama、vLLM 等跑在自己机器上的，模型登记里厂商是“本地”的那几种）。
	// 本地模型不按 token 收钱，没人看着时也不限 token，只在跑得久、用得多时提醒（见 Limits、LocalNotice）。
	// “其它兼容接口”不算本地：分不清背后是谁的服务，按外部模型对待。
	Local bool
}

// BudgetFor 按上下文长度缩小一项预算：不知道上下文长度（0）时原样返回 configured，
// 否则不超过上下文长度的 share（例如 0.2）。configured 为 0（表示不限）时也按比例给一个上限。
func (c ModelChoice) BudgetFor(configured int, share float64) int {
	if c.ContextWindow <= 0 {
		return configured
	}
	limit := int(float64(c.ContextWindow) * share)
	if configured <= 0 || limit < configured {
		return limit
	}
	return configured
}

// UsageLabel 是用量统计里这个模型的名字（不受自定义名称影响，同一个模型配了两个 key 也算一个）。
func (c ModelChoice) UsageLabel() string {
	if c.Provider == "" || c.Provider == c.Version {
		return c.Version
	}
	return c.Provider + " · " + c.Version
}

// FixedModel 把一个固定的模型包装成 ModelSource，供测试和不需要切换模型的场合使用。
func FixedModel(chatModel model.ToolCallingChatModel, name string) ModelSource {
	return fixedModel{ModelChoice{Name: name, Provider: name, Version: name, Model: chatModel}}
}

type fixedModel struct{ choice ModelChoice }

func (f fixedModel) Pick(uint) ModelChoice { return f.choice }

// Usage 是一轮对话消耗的 token（按模型接口返回的用量累加；模型不返回用量时为 0），以及模型思考了多久。
type Usage struct {
	InputTokens  int `json:"input_tokens"`  // 输入（提示词 + 历史 + 工具结果），每次调用模型都会重新计算一遍
	OutputTokens int `json:"output_tokens"` // 输出（模型写的文字和工具调用）
	Calls        int `json:"calls"`         // 调用了几次模型
	// Thinking 是思考型模型本轮各次调用的思考时长之和（见 readAssistantMessage），页面在答复上方显示“思考了 N 秒”。
	// 没有思考过程的模型、不逐字输出时为 0。失败那次调用的思考时间也算（token 拿不到，时间是实打实等了的）。
	Thinking time.Duration `json:"-"`
}

// Total 是输入和输出之和。
func (u Usage) Total() int { return u.InputTokens + u.OutputTokens }

// Add 累加模型一次输出报告的用量。
func (u *Usage) Add(msg *schema.Message) {
	u.Calls++
	if msg == nil || msg.ResponseMeta == nil || msg.ResponseMeta.Usage == nil {
		return
	}
	usage := msg.ResponseMeta.Usage
	u.InputTokens += usage.PromptTokens
	u.OutputTokens += usage.CompletionTokens
	// 个别服务只报总数，不分输入输出：算作输入，保证总数不丢。
	if usage.PromptTokens == 0 && usage.CompletionTokens == 0 {
		u.InputTokens += usage.TotalTokens
	}
}
