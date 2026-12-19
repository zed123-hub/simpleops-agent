package agent

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"unicode/utf8"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// 本文件是 token 上限的“调用前检查”。
//
// 早先是一次调用结束后才看用量：已用的加上“这一次的用量”会超就停。可下一次调用的输入会把前面的内容
// 全部带上，总是比这一次多，所以还是会超（实测：上限 1.2 万，用了 13179）。
//
// 现在给模型套一层 budgetGuard：每次调用模型之前，先估这一次的输入有多少 token
// （用上一次厂商报告的真实输入量，加上新增内容的估算），再预留这一次的输出和最后整理答复要用的量；
// 放不下就不发这次调用，返回 errTokenBudget，由 Runner 转去整理阶段性答复。
// 整理答复时同样先估算：放得下就限制输出长度后调用模型，放不下就不调用模型，直接列出已经查到的结果。
// 这样累计用量不会超过上限（估算偏差除外，估算故意偏大）。
//
// 同一个 guard 还管“调用模型最多几次”（maxCalls）和“上限什么时候生效”（active）：
//   - 任务、故障自动调查一开始就没人看着：上限一直生效（active 为 nil），轮数交给 Eino 的 MaxIterations。
//   - 网页回答有人看着时不限；页面关掉一段时间以后才算没人看着（active 返回 true），这时才按上限停。
//     轮数没法中途交给 Eino（它在创建 Agent 时就定了），所以由 guard 在调用模型前数次数。

// errTokenBudget 表示再调用一次模型就会超过 token 上限。
var errTokenBudget = errors.New("token 上限")

// errCallBudget 表示调用模型的次数到了上限（没人看着的网页回答，见 Limits.Unattended）。
var errCallBudget = errors.New("轮数上限")

// 预留量：一次中间调用的输出（工具调用一般很短），以及最后整理答复的输出。
const (
	// reserveStepOutput 是一次中间调用的输出：工具调用本身很短，但思考型模型的思考也算在输出里。
	reserveStepOutput = 2000
	minAnswerOutput   = 300  // 整理答复至少要能写这么多，不够就不调用模型
	maxAnswerOutput   = 2000 // 整理答复的正文最多写这么多（阶段性答复不需要太长）
	// answerThinkingRoom 是给思考型模型留的思考余量。GLM、DeepSeek 等把思考过程也算在输出里：
	// 只给 2000 时常常想完就到顶了，正文是空的（12-19 故障 #1 的“模型没有给出答复”）。
	// 思考关不掉的模型不少（GLM-5.3 起强制思考），各家关思考的参数也不统一，所以不关，只留够余量。
	answerThinkingRoom = 8000
	// reserveAnswerOutput 是到达 token 上限前给最后整理答复留的输出额度：正文加思考余量。
	// rc.8 只留了 1000，真到顶时答复只剩一两千可写，思考型模型想一会儿就写满了（结束原因 length）。
	reserveAnswerOutput = maxAnswerOutput + answerThinkingRoom
)

// budgetGuard 记着本轮已经用了多少 token、调用了几次模型，并在每次调用模型前检查放不放得下。
// 同一轮里 WithTools 生成的模型共用同一个 guard。
type budgetGuard struct {
	max int // token 上限，0 表示不限 token（本地模型，或者只限轮数）
	// maxCalls 是调用模型的次数上限，0 表示这里不数（固定的轮数上限交给 Eino 的 MaxIterations）。
	maxCalls int
	// active 不为 nil 时，上限只在它返回 true 时生效（网页回答：页面关掉、没人看着以后）。为 nil 时一直生效。
	active func() bool

	mu   sync.Mutex
	used int // 已经结束的调用报告的用量
	// pending 是流式调用正在读的这一次的用量（流里最后一块才带用量），下一次检查时并入 used。
	pending int
	calls   int
	// tools 是交给模型的工具定义的估算量：厂商报告的输入量里包含它，校准时要算上。
	tools int
	// 上一次调用的输入：消息条数、估算值（含工具定义）、厂商报告的真实值。用来校准估算。
	lastLen, lastEstimate, lastPrompt int
}

func newBudgetGuard(max int) *budgetGuard { return &budgetGuard{max: max} }

// enforced 返回现在上限生不生效。
func (g *budgetGuard) enforced() bool { return g.active == nil || g.active() }

// tokenCap 返回现在生效的 token 上限，0 表示现在不限（没设 token 上限，或者还有人看着）。
func (g *budgetGuard) tokenCap() int {
	if g == nil || g.max <= 0 || !g.enforced() {
		return 0
	}
	return g.max
}

// estimateText 粗估一段文字的 token 数：英文、数字、符号大约 3.5 个字符一个 token，中文等大约一个字一个 token。
// 故意偏大一点，宁可早停也不要超。
func estimateText(text string) int {
	ascii, other := 0, 0
	for _, r := range text {
		if r < utf8.RuneSelf {
			ascii++
		} else {
			other++
		}
	}
	return ascii*2/7 + other + 1
}

// estimateMessages 粗估一组消息的 token 数（内容 + 工具调用参数 + 每条消息的固定开销）。
func estimateMessages(msgs []*schema.Message) int {
	n := 0
	for _, m := range msgs {
		if m == nil {
			continue
		}
		n += 4 + estimateText(m.Content) + estimateText(m.ReasoningContent)
		for _, c := range m.ToolCalls {
			n += 8 + estimateText(c.Function.Name) + estimateText(c.Function.Arguments)
		}
	}
	return n
}

// estimateTools 粗估工具定义（名字、说明、参数结构）的 token 数。
func estimateTools(tools []*schema.ToolInfo) int {
	n := 0
	for _, t := range tools {
		if t == nil {
			continue
		}
		n += 10 + estimateText(t.Name) + estimateText(t.Desc)
		if t.ParamsOneOf != nil {
			if js, err := t.ParamsOneOf.ToJSONSchema(); err == nil && js != nil {
				if raw, err := json.Marshal(js); err == nil {
					n += estimateText(string(raw))
				}
			}
		}
	}
	return n
}

// ratio 是“厂商报告的输入 / 估算的输入”，估算偏小时把新增内容按比例放大；只放大不缩小，最多 3 倍。调用方持有锁。
func (g *budgetGuard) ratio() float64 {
	if g.lastPrompt <= 0 || g.lastEstimate <= 0 {
		return 1
	}
	r := float64(g.lastPrompt) / float64(g.lastEstimate)
	return min(max(r, 1), 3)
}

// settle 把流式调用读完后的用量并入已用量。调用方持有锁。
func (g *budgetGuard) settle() {
	g.used += g.pending
	g.pending = 0
}

// Used 返回本轮到目前为止报告的用量。
func (g *budgetGuard) Used() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settle()
	return g.used
}

// estimateInput 估算这次调用的输入：上一次的真实输入 + 新增消息的估算（按上一次的真实/估算比例放大）。
// 没有上一次（或消息不是在上一次的基础上追加的）时直接估算全部。调用方持有锁。
func (g *budgetGuard) estimateInput(input []*schema.Message) int {
	if g.lastPrompt > 0 && len(input) >= g.lastLen {
		return g.lastPrompt + int(float64(estimateMessages(input[g.lastLen:]))*g.ratio())
	}
	return int(float64(estimateMessages(input)+g.tools) * g.ratio())
}

// EstimateInput 是给整理阶段性答复用的估算（加锁版）：整理答复不带工具定义，消息是重新拼的，整体估算再按比例放大。
func (g *budgetGuard) EstimateInput(input []*schema.Message) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settle()
	return int(float64(estimateMessages(input)) * g.ratio())
}

// before 在调用模型前检查：第一次调用总是放行（不调用就什么都做不了）；之后上限生效时，
// 调用次数到了 maxCalls 返回 errCallBudget；放不下“这一次的输入 + 输出” 再加上 “最后整理答复的输入 + 输出”，
// 返回 errTokenBudget。
func (g *budgetGuard) before(input []*schema.Message) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settle()
	est := g.estimateInput(input)
	if g.calls > 0 && g.enforced() {
		if g.maxCalls > 0 && g.calls >= g.maxCalls {
			return errCallBudget
		}
		if g.max > 0 && g.used+est+reserveStepOutput+est+reserveAnswerOutput > g.max {
			return errTokenBudget
		}
	}
	g.calls++
	g.lastLen, g.lastEstimate = len(input), estimateMessages(input)+g.tools
	g.lastPrompt = 0
	return nil
}

// record 记下一次调用报告的用量。streaming 为 true 时先记在 pending（流里可能有多块带用量，取最后一块）。
func (g *budgetGuard) record(usage *schema.TokenUsage, streaming bool) {
	if usage == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	total := usage.PromptTokens + usage.CompletionTokens
	prompt := usage.PromptTokens
	if total == 0 { // 个别服务只报总数：当作输入
		total, prompt = usage.TotalTokens, usage.TotalTokens
	}
	if streaming {
		g.pending = total
	} else {
		g.used += total
	}
	g.lastPrompt = prompt
}

// budgetModel 是套了 budgetGuard 的模型。
type budgetModel struct {
	inner model.ToolCallingChatModel
	guard *budgetGuard
}

func (m *budgetModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	if err := m.guard.before(input); err != nil {
		return nil, err
	}
	msg, err := m.inner.Generate(ctx, input, opts...)
	if err == nil && msg != nil && msg.ResponseMeta != nil {
		m.guard.record(msg.ResponseMeta.Usage, false)
	}
	return msg, err
}

func (m *budgetModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	if err := m.guard.before(input); err != nil {
		return nil, err
	}
	stream, err := m.inner.Stream(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderWithConvert(stream, func(chunk *schema.Message) (*schema.Message, error) {
		if chunk != nil && chunk.ResponseMeta != nil && chunk.ResponseMeta.Usage != nil {
			m.guard.record(chunk.ResponseMeta.Usage, true)
		}
		return chunk, nil
	}), nil
}

func (m *budgetModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	inner, err := m.inner.WithTools(tools)
	if err != nil {
		return nil, err
	}
	m.guard.mu.Lock()
	m.guard.tools = estimateTools(tools)
	m.guard.mu.Unlock()
	return &budgetModel{inner: inner, guard: m.guard}, nil
}
