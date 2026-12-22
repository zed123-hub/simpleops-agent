package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
// 思考型模型（GLM-5.3 起强制思考）一步的思考就可能有一两万 token，远不止预留的 2000（rc.9 上的一次调查：
// glm-5.3-flash 想了 8 分半，输出 3 万）。所以中间调用的预留按本轮实际见到的最大输出算（stepReserve），
// 快到上限时还给这一次限制输出长度（stepCap），保证留给最后整理答复的额度不被一次长思考吃掉。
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
	// 只给 2000 时常常想完就到顶了，正文是空的（表现为“模型没有给出答复”）。
	// 思考关不掉的模型不少（GLM-5.3 起强制思考），各家关思考的参数也不统一，所以不关，只留够余量。
	answerThinkingRoom = 8000
	// reserveAnswerOutput 是到达 token 上限前给最后整理答复留的输出额度：正文加思考余量。
	// rc.8 只留了 1000，真到顶时答复只剩一两千可写，思考型模型想一会儿就写满了（结束原因 length）。
	reserveAnswerOutput = maxAnswerOutput + answerThinkingRoom
	// firstStepOutput 是第一次调用至少能输出多少（思考 + 第一批工具调用）。上限小到放不下“这一次 + 最后的结论”时，
	// 第一次调用照样放行，但以前按剩下的额度只给 reserveStepOutput（2000）：GLM 必须思考，想到一半就被截断，
	// 一条也没查（rc.13 上，上限 3 万、每次输入约 1.2 万）。所以第一次至少给这么多，先把查询发出去；
	// 结论写不下时由程序列出查到的结果。
	firstStepOutput = reserveStepOutput + answerThinkingRoom
	// stepCapBelow：这一次剩下能输出的量少于它时，才给中间调用传输出长度上限（max_tokens）。
	// 离上限还远时不传：有的厂商不接受超过自己输出上限（8K～32K 不等）的 max_tokens，传大了反而报错；
	// 离上限远时也用不着，按实际输出预留（stepReserve）就够了。
	stepCapBelow = 16000
	// subAgentStepCap 是子 Agent 每一次调用的输出上限（max_tokens）。子 Agent 的额度只有几万，
	// 不能像主管那样“剩得多就不传”：推理模型不设上限时一次能写 32K～64K，整轮就超了。
	// 取 8000：常见厂商里最小的输出上限是 8K（例如 DeepSeek 的对话模型），传这个数都接受；
	// 一步“思考 + 调工具”或者交一份 800 字的报告够用。剩下的额度更少时按剩下的给。
	subAgentStepCap = 8000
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
	// stepOutput 是本轮中间调用报告过的最大输出量（含思考），预留下一次的输出时按它算。
	stepOutput int
	// lastCap 是上一次调用限制的输出长度（0 表示没限制），用来判断“写到长度上限”是不是额度不够造成的。
	lastCap int
	// tools 是这一次交给模型的工具定义的估算量：厂商报告的输入量里包含它，校准时要算上。
	// Eino 每次调用模型时用 model.WithTools 选项传工具（见 budgetModel.toolsIn），挑工具以后每一步带的可能不一样。
	tools int
	// 上一次调用的输入：消息条数、估算值（含工具定义）、工具定义的估算量、厂商报告的真实值。用来校准估算。
	lastLen, lastEstimate, lastTools, lastPrompt int
	// reserved 是派出去、还没结束的子 Agent 领走的额度（team.go）：主管自己调用模型时当作已经用掉，
	// 子 Agent 结束时换成它实际用掉的（release）。子 Agent 用自己的 guard 管住不超过领到的量。
	reserved int
	// perCall 为 true 是子 Agent 的额度（team_agent.go）：max 就是领到的量，0 也是 0（不是“不限”）；
	// 每一次调用（包括第一次）都要放得下“这一次的输入 + 输出”，放不下就不调用。不为最后的结论预留：
	// 子 Agent 额度用完时由程序按它查到的结果替它写报告（team.limitReport），不再调用模型。
	// 主管的 guard 第一次调用总是放行（不调用就什么都做不了），子 Agent 不能这样：每个子 Agent 都有自己的 guard，
	// 第一次都放行的话，同时派 6 个就能多出 6 次不受检查的调用。
	perCall bool
}

// spent 是已经用掉的加上子 Agent 领走的。调用方持有锁。
func (g *budgetGuard) spent() int { return g.used + g.reserved }

// reserve 给一个子 Agent 领额度：剩余额度（上限 - 已用 - 已领）的 1/share。
// 平均分下来不到 floor（一个子 Agent 至少要的量，够它查一两步）时，只要不超过剩余的一半（主管至少留一半写结论）就按 floor 给；
// 还是不到 floor、并且上限现在生效，就不领（ok 为 false，不派）。上限暂不生效（有人看着）时照样领，
// 领到多少算多少（可能是 0）：页面关掉后上限生效，子 Agent 也得在领到的额度里。
// 不限 token 时返回 0、true（子 Agent 只受轮数限制）。
func (g *budgetGuard) reserve(share, floor int) (n int, ok bool) {
	if g == nil || g.max <= 0 || share <= 0 {
		return 0, true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settle()
	left := max(g.max-g.spent(), 0)
	n = left / share
	if n < floor {
		n = max(n, min(floor, left/2))
	}
	if n < floor && g.enforced() {
		return 0, false
	}
	g.reserved += n
	return n, true
}

// release 子 Agent 结束：领走的额度还回来，记上它实际用掉的（free 为 true 表示它用的是本地模型，不按 token 算）。
func (g *budgetGuard) release(reserved int, spent Usage, free bool) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reserved = max(g.reserved-reserved, 0)
	if !free {
		g.used += spent.Total()
	}
}

// remaining 返回还能用多少（上限 - 已用 - 已领）；不限 token 时返回 -1。
func (g *budgetGuard) remaining() int {
	if g == nil || g.max <= 0 {
		return -1
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settle()
	return max(g.max-g.spent(), 0)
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

// estimateInput 估算这次调用的输入：上一次的真实输入 + 新增消息的估算 + 工具定义的增减（都按上一次的真实/估算比例放大）。
// 没有上一次（或消息不是在上一次的基础上追加的）时直接估算全部。调用方持有锁。
func (g *budgetGuard) estimateInput(input []*schema.Message) int {
	if g.lastPrompt > 0 && len(input) >= g.lastLen {
		added := estimateMessages(input[g.lastLen:]) + g.tools - g.lastTools
		return max(g.lastPrompt+int(float64(added)*g.ratio()), 0)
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

// answerInput 估算最后整理答复的输入：和这一次调用差不多，但整理答复不带工具定义（见 Runner.answerFromRecords），
// 所以扣掉工具说明（按上一次的真实/估算比例放大）。调用方持有锁。
//
// 整理答复的系统提示词其实还要短得多（buildAnswerInstruction，比完整的少三四千 token），这里故意不扣：
// 扣了会多放行一步查询，省下来的又被吃掉，结论照样只剩一点点（rc.14 上，3 万上限只剩约 1k，GLM 想完就到顶）。
// 不扣，省下来的就都留给写结论。
func (g *budgetGuard) answerInput(est int) int {
	return max(est-int(float64(g.tools)*g.ratio()), 0)
}

// spareAfterNext 返回给主管留够“下一次调用（输入 conv + 一步输出）+ 最后整理答复”以后还剩多少额度（可能是负数）；
// limited 为 false 表示现在不限 token。复核员这类不经过 budgetModel、直接调用模型的，只能花这个数以内的，
// 不能把写答复的那份吃掉（review.go）。
func (g *budgetGuard) spareAfterNext(conv []*schema.Message) (spare int, limited bool) {
	if g.tokenCap() <= 0 {
		return 0, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settle()
	est := g.estimateInput(conv)
	return g.max - g.spent() - est - g.stepReserve() - g.answerInput(est) - reserveAnswerOutput, true
}

// stepReserve 是给下一次中间调用预留的输出：至少 reserveStepOutput，本轮见过更长的就按最长的算。调用方持有锁。
func (g *budgetGuard) stepReserve() int { return max(reserveStepOutput, g.stepOutput) }

// before 在调用模型前检查：第一次调用总是放行（不调用就什么都做不了）；之后上限生效时，
// 调用次数到了 maxCalls 返回 errCallBudget；放不下“这一次的输入 + 输出” 再加上 “最后整理答复的输入 + 输出”，
// 返回 errTokenBudget。
//
// 放行时返回这一次的输出长度上限（0 表示不限）：扣掉这一次的输入和最后整理答复要用的量，剩下的少于 stepCapBelow 时
// 就限制这一次最多输出这么多（至少 reserveStepOutput），一次想得很长也吃不到留给答复的那份。
//
// tools 是这一次带的工具定义的估算量，小于 0 表示调用选项里没带（沿用 WithTools 时记下的）。
func (g *budgetGuard) before(input []*schema.Message, tools int) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settle()
	if tools >= 0 {
		g.tools = tools
	}
	est := g.estimateInput(input)
	if g.perCall {
		return g.beforeCallLocked(input, est)
	}
	answer := g.answerInput(est)
	first := g.calls == 0
	if !first && g.enforced() {
		if g.maxCalls > 0 && g.calls >= g.maxCalls {
			return 0, errCallBudget
		}
		if g.max > 0 && g.spent()+est+g.stepReserve()+answer+reserveAnswerOutput > g.max {
			return 0, errTokenBudget
		}
	}
	g.calls++
	g.lastLen, g.lastEstimate, g.lastTools = len(input), estimateMessages(input)+g.tools, g.tools
	g.lastPrompt = 0
	g.lastCap = 0
	if g.max > 0 && g.enforced() {
		if room := g.max - g.spent() - est - answer - reserveAnswerOutput; room < stepCapBelow {
			g.lastCap = max(room, reserveStepOutput)
			if first && g.lastCap < firstStepOutput {
				// 第一次调用放不下“这一次 + 最后的结论”：先保证把第一批查询发出去（见 firstStepOutput），
				// 但不超过整个上限减去这一次的输入。
				g.lastCap = max(min(firstStepOutput, g.max-g.spent()-est), reserveStepOutput)
			}
		}
	}
	return g.lastCap, nil
}

// beforeCallLocked 是子 Agent 的检查（perCall）：上限生效时每一次都要放得下“这一次的输入 + 一步的输出”，
// 放得下就把这一次的输出限制在剩下的额度里。调用方持有锁。
func (g *budgetGuard) beforeCallLocked(input []*schema.Message, est int) (int, error) {
	if g.enforced() {
		if g.maxCalls > 0 && g.calls >= g.maxCalls {
			return 0, errCallBudget
		}
		if g.spent()+est+reserveStepOutput > g.max {
			return 0, errTokenBudget
		}
	}
	g.calls++
	g.lastLen, g.lastEstimate, g.lastTools = len(input), estimateMessages(input)+g.tools, g.tools
	g.lastPrompt = 0
	g.lastCap = 0
	if g.enforced() {
		// 前面已经保证 room ≥ reserveStepOutput；总是传输出上限，不超过剩下的额度
		g.lastCap = min(max(g.max-g.spent()-est, reserveStepOutput), subAgentStepCap)
	}
	return g.lastCap, nil
}

// beforeAnswer 是查询模型查完、改由强模型写结论的那一次调用前的检查（phased.go）。这一次本身就是结论，
// 不用像 before 那样再为“下一步和最后的结论”预留，只要放得下这一次的输入和结论的输出；
// 输出长度按剩下的额度限制（剩得多时不限）。这一次替的是查询模型刚才那一步，不再数一次调用次数。
func (g *budgetGuard) beforeAnswer(input []*schema.Message, tools int) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settle()
	if tools >= 0 {
		g.tools = tools
	}
	est := g.estimateInput(input)
	if g.max > 0 && g.enforced() && g.spent()+est+minAnswerOutput > g.max {
		return 0, errTokenBudget
	}
	g.lastLen, g.lastEstimate, g.lastTools = len(input), estimateMessages(input)+g.tools, g.tools
	g.lastPrompt = 0
	g.lastCap = 0
	if g.max > 0 && g.enforced() {
		if room := g.max - g.spent() - est; room < stepCapBelow {
			g.lastCap = max(room, minAnswerOutput)
		}
	}
	return g.lastCap, nil
}

// beforeFree 是本地查询模型（用量不算进上限，见 phased.go）调用前的检查：它自己这一次的输入输出不算，
// 只要还放得下最后由强模型写的结论（输入和这一次差不多，加上结论的输出）；调用次数照样数。不限制它的输出长度。
func (g *budgetGuard) beforeFree(input []*schema.Message, tools int) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settle()
	if tools >= 0 {
		g.tools = tools
	}
	est := g.estimateInput(input)
	if g.calls > 0 && g.enforced() {
		if g.maxCalls > 0 && g.calls >= g.maxCalls {
			return 0, errCallBudget
		}
		if g.max > 0 && g.spent()+est+reserveAnswerOutput > g.max {
			return 0, errTokenBudget
		}
	}
	g.calls++
	g.lastLen, g.lastEstimate, g.lastTools = len(input), estimateMessages(input)+g.tools, g.tools
	g.lastPrompt = 0
	g.lastCap = 0
	return 0, nil
}

// answerStepKey 标记“查询模型查完、由强模型写结论”的那一次调用（phased.go 放进 context，budgetModel 看它选检查方式）。
type answerStepKey struct{}

// withAnswerStep 返回带“写结论”标记的 context。
func withAnswerStep(ctx context.Context) context.Context {
	return context.WithValue(ctx, answerStepKey{}, true)
}

// check 是 budgetModel 调用模型前的检查：写结论那一次用 beforeAnswer，本地的查询模型用 beforeFree，别的用 before。
func (m *budgetModel) check(ctx context.Context, input []*schema.Message, opts []model.Option) (int, error) {
	if answer, _ := ctx.Value(answerStepKey{}).(bool); answer {
		return m.guard.beforeAnswer(input, toolsIn(opts))
	}
	if m.free {
		return m.guard.beforeFree(input, toolsIn(opts))
	}
	return m.guard.before(input, toolsIn(opts))
}

// suggestedCap 按“查 5 步再整理答复”估一个够用的 token 上限：每步的输入加输出，再加整理答复的额度，向上取整到万。
// perCall 是每次调用模型光输入要多少（上一次厂商报告的，没有时用估算）。调用方持有锁。
func (g *budgetGuard) suggestedCap() (perCall, suggest int) {
	perCall = max(g.lastPrompt, g.lastEstimate)
	suggest = (perCall+g.stepReserve())*5 + perCall + reserveAnswerOutput
	return perCall, (suggest + 9999) / 10000 * 10000
}

// tooSmallNote 是一条结果都没查到就到了 token 上限时给人看的说明：每次调用要多少、建议调到多少。
func (g *budgetGuard) tooSmallNote() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settle()
	perCall, suggest := g.suggestedCap()
	return fmt.Sprintf("这次的 token 上限（%d）太小，还没查到任何结果：每次调用模型光输入就要约 %d token（提示词和全部工具的说明），"+
		"思考型模型每一步还要再想上千到上万 token。建议把上限调到 %d 以上。", g.max, perCall, suggest)
}

// raiseNote 是查到了结果、但剩下的额度不够让模型整理答复（只能由程序列出结果）时附在最后的建议：
// 每次调用要多少、建议调到多少。有一次调查里 3 万的上限查完一步就只剩列表，以前只说“可以调高上限”，不知道调多少。
func (g *budgetGuard) raiseNote() string {
	if g == nil || g.max <= 0 {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settle()
	perCall, suggest := g.suggestedCap()
	if suggest <= g.max {
		return ""
	}
	return fmt.Sprintf("这次每次调用模型光输入就要约 %d token（提示词、工具说明和查到的结果），上限 %d 只够查这么多。"+
		"想让模型查得更深、自己写出结论，建议把上限调到 %d 以上。", perCall, g.max, suggest)
}

// cutShort 判断一次没有工具调用的输出是不是被上面的输出长度上限截断的（写到一半、或者还在思考就到顶了）：
// 这说明额度不够再查了，不是模型认为查完了，Runner 转去整理阶段性答复。
func (g *budgetGuard) cutShort(msg *schema.Message) bool {
	if g == nil || msg == nil || msg.ResponseMeta == nil {
		return false
	}
	g.mu.Lock()
	capped := g.lastCap > 0
	g.mu.Unlock()
	return capped && isLengthFinish(msg.ResponseMeta.FinishReason)
}

// isLengthFinish 判断结束原因是不是“到了输出长度上限”（OpenAI 兼容接口是 length，Responses 接口是 max_output_tokens）。
func isLengthFinish(reason string) bool {
	switch reason {
	case "length", "max_output_tokens", "max_tokens":
		return true
	}
	return false
}

// record 记下一次调用报告的用量。streaming 为 true 时先记在 pending（流里可能有多块带用量，取最后一块）。
// free 为 true 时只用来校准估算，不累计用量（本地的查询模型）。
func (g *budgetGuard) record(usage *schema.TokenUsage, streaming, free bool) {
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
	g.lastPrompt = prompt
	if free { // 本地的查询模型：只用来校准下一次的输入估算，它的输出不占上限，也不用为它预留
		return
	}
	// 流式调用可能有几块带用量（累计值），取最大的就是这一次的输出量
	g.stepOutput = max(g.stepOutput, usage.CompletionTokens)
	if streaming {
		g.pending = total
	} else {
		g.used += total
	}
}

// add 记一笔不经过 budgetModel 的调用（复核员，review.go）：只累加用量，不改 lastPrompt、stepOutput 这些主管自己的
// 估算基准。free 为 true（本地模型）时不占上限，什么都不记。
func (g *budgetGuard) add(usage *schema.TokenUsage, free bool) {
	if g == nil || usage == nil || free {
		return
	}
	total := usage.PromptTokens + usage.CompletionTokens
	if total == 0 {
		total = usage.TotalTokens
	}
	g.mu.Lock()
	g.used += total
	g.mu.Unlock()
}

// lastInput 返回最近放行的那次调用的输入（估算，含工具定义）。
func (g *budgetGuard) lastInput() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.lastEstimate
}

// recordBroken 记一次输出读到一半断掉的调用（网络断开、到时长上限被掐断）：厂商照样计费，按这次的输入（input，lastInput 估的）
// 和已经收到的部分 got 估一个数算进已用量，不然后面以为额度还剩很多。got 里已经带着厂商用量的，record 已经记过。
func (g *budgetGuard) recordBroken(input int, got []*schema.Message, free bool) {
	if free {
		return
	}
	for _, chunk := range got {
		if reportsUsage(chunk) {
			return
		}
	}
	if partial, err := schema.ConcatMessages(got); err == nil {
		input += estimateMessages([]*schema.Message{partial})
	}
	g.mu.Lock()
	g.used += input
	g.mu.Unlock()
}

// budgetModel 是套了 budgetGuard 的模型。
type budgetModel struct {
	inner model.ToolCallingChatModel
	guard *budgetGuard
	// free 为 true 表示这个模型的用量不算进 token 上限（本地的查询模型，见 phased.go）：
	// 调用前照样检查放不放得下最后的结论，只是不累计它用掉的 token。
	free bool
}

// toolsIn 估算这一次调用选项里带的工具定义（Eino 的 ChatModelAgent 每次调用都用 model.WithTools 传），没带时返回 -1。
func toolsIn(opts []model.Option) int {
	if tools := model.GetCommonOptions(nil, opts...).Tools; tools != nil {
		return estimateTools(tools)
	}
	return -1
}

func (m *budgetModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	limit, err := m.check(ctx, input, opts)
	if err != nil {
		return nil, err
	}
	msg, err := m.inner.Generate(ctx, input, withOutputCap(opts, limit)...)
	if err == nil && msg != nil && msg.ResponseMeta != nil {
		m.guard.record(msg.ResponseMeta.Usage, false, m.free)
	}
	return msg, err
}

func (m *budgetModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	limit, err := m.check(ctx, input, opts)
	if err != nil {
		return nil, err
	}
	stream, err := m.inner.Stream(ctx, input, withOutputCap(opts, limit)...)
	if err != nil {
		return nil, err
	}
	sent := m.guard.lastInput()
	var got []*schema.Message
	broken := false
	return schema.StreamReaderWithConvert(stream, func(chunk *schema.Message) (*schema.Message, error) {
		if reportsUsage(chunk) {
			m.guard.record(chunk.ResponseMeta.Usage, true, m.free)
		}
		if chunk != nil {
			got = append(got, chunk)
		}
		return chunk, nil
	}, schema.WithErrWrapper(func(err error) error {
		if !broken { // 断了以后可能还会再读到错误，只记一次
			broken = true
			m.guard.recordBroken(sent, got, m.free)
		}
		return err
	})), nil
}

// withOutputCap 在调用选项后面加上输出长度上限（limit 为 0 时原样返回）。调用方自己限制过更短的，以更短的为准。
func withOutputCap(opts []model.Option, limit int) []model.Option {
	if limit <= 0 {
		return opts
	}
	if own := model.GetCommonOptions(nil, opts...).MaxTokens; own != nil && *own <= limit {
		return opts
	}
	return append(append([]model.Option{}, opts...), model.WithMaxTokens(limit))
}

func (m *budgetModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	inner, err := m.inner.WithTools(tools)
	if err != nil {
		return nil, err
	}
	m.guard.mu.Lock()
	m.guard.tools = estimateTools(tools)
	m.guard.mu.Unlock()
	return &budgetModel{inner: inner, guard: m.guard, free: m.free}, nil
}
