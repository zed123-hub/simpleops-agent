package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"strings"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// Runner 负责运行一轮对话。服务启动时创建一个，所有对话共用（它本身不保存对话状态）。
type Runner struct {
	models    ModelSource
	streaming bool
	notice    LocalNotice // 本地模型跑得久、用得多时提醒（见 notice.go），零值表示不提醒
}

// NewRunner 创建 Runner。
func NewRunner(models ModelSource, streaming bool) *Runner {
	return &Runner{models: models, streaming: streaming}
}

// SetLocalNotice 设置本地模型的提醒线（config.yaml 的 agent.local_model_notice），服务启动时调用一次。
func (r *Runner) SetLocalNotice(n LocalNotice) { r.notice = n }

// Limits 是一次运行的上限，0 表示不限。到了上限不会报错，而是根据已经查到的结果给出阶段性答复。
//
// 什么时候有上限（docs/design/04 “无人值守的上限”）：
//   - 网页会话有人看着、可以随时停止，不设上限（Limits 零值），长期会话靠记忆摘要一直聊下去。
//   - 没人看着的场景（告警自动调查、任务、开发助手起草）必须有上限：Unattended 为 nil，上限从头到尾生效。
//   - 网页回答跑着跑着页面关了：对话服务填 Unattended，页面关掉一段时间以后上限才生效。
//
// token 上限只管外部模型（按 token 收钱的第三方接口）；本地模型不限 token，跑得久、用得多时只提醒（LocalNotice）。
// 轮数上限两种模型都管：没人看着时，它是防止死循环的最后一道闸。
type Limits struct {
	MaxIterations int // “模型思考 → 发出一批工具调用”最多几轮
	// MaxTokens 是累计消耗的 token 上限（按模型返回的用量统计；模型不返回用量时无法限制），只对外部模型生效。
	// 每次调用模型之前先估算这一次和最后整理答复要用的量，放不下就不再调用（见 budget.go），累计用量不超过上限。
	MaxTokens int
	// CrossEnv 为 true 表示没人看着时也允许查同一项目别的环境（打开了“允许查别的环境”的任务，环境比对用）。
	// 有人看着的会话本来就能查，不看这个。
	CrossEnv bool
	// Unattended 不为 nil 时，上面两项上限只在它返回 true（现在没人看着）时生效：网页回答用，
	// 页面关掉一段时间后返回 true，又有人打开看时返回 false。为 nil 时上限一直生效（任务、自动调查）。
	// 生效时按整次回答累计算：有人看着时用掉的轮数和 token 也算在内。
	Unattended func() bool
}

// AlwaysUnattended 表示这次运行从头到尾没人看着（任务、故障自动调查、开发助手起草）：有上限，并且不是“页面关了才生效”的那种。
// 对话服务据此收紧工具（联网查资料要单独允许、默认只查本环境）、答复语言按环境设定。
func (l Limits) AlwaysUnattended() bool {
	return l.Unattended == nil && (l.MaxIterations > 0 || l.MaxTokens > 0)
}

// toolResultShare 是知道模型上下文长度时，工具结果预算最多占上下文的比例（其余留给说明、工具定义、最近原话和答复）。
const toolResultShare = 0.4

// unlimitedIterations 代表“不限轮数”。Eino 把 0 当成默认值 20，所以传一个足够大的数。
const unlimitedIterations = math.MaxInt32

// Pick 返回指定 ID 的模型（0 或不可用时是默认模型）。对话服务在本轮开始时取一次，
// 推给页面显示，再放进 TurnInput.Model，保证显示的和实际用的是同一个模型。
func (r *Runner) Pick(id uint) ModelChoice {
	return r.models.Pick(id)
}

// TurnInput 是运行一轮对话需要的全部输入。
type TurnInput struct {
	Project  *inventory.Project
	Env      *inventory.Environment
	Scope    inventory.Scope
	History  []*schema.Message // 之前的对话（短期记忆），不含本轮问题
	Question string
	Tools    *tools.Toolset // 本轮专属的工具（已绑定项目环境和证据记录器）
	// Skills 是系统提示词里“技能”那一段（skill 包生成，固定加载的全文 + 自动匹配的候选），为空表示没有技能。
	Skills string
	// Knowledge 是系统提示词里“知识库里可能相关的文档”那一段（对话服务按问题的关键词粗查生成），为空表示没有。
	Knowledge string
	// Attachments 是系统提示词里“本会话的附件”那一段（附件清单），为空表示会话里没有附件。
	// 本轮附件的内容不在这里，已经接在 Question 后面。
	Attachments string
	// Memory 是系统提示词里“本会话较早内容的摘要”和“本会话之前查到的资料”两段（见 chat/memory.go、carry.go），为空表示没有。
	Memory string
	// ToolResultTokens 是本轮工具结果累计的预算（估算 token），超过时把较早的工具结果换成摘要（compact.go）。0 表示不压缩。
	ToolResultTokens int
	Limits           Limits // 本轮的上限，零值表示不限
	// Model 是本轮用的模型（对话服务用 Runner.Pick 取得）；为空时用默认模型。
	Model ModelChoice
	// Language 是答复用什么语言（见 AnswerLanguage）：有人提问时跟着提问的语言走，没人提问时用环境的设定。
	Language AnswerLanguage
	// ForceTools 是本轮前几次调用模型时必须调用的工具（见 forced.go）：第 i 次调用模型时强制调用第 i 个。
	// 对话服务在“有迹象要查知识库 / 官方手册”时填，例如 [search_knowledge] 或 [search_knowledge, read_simpleops_docs]。
	// 本轮没有这个工具时跳过；模型接口不支持指定工具时退回让模型自己决定。
	ForceTools []string
}

// Step 是本轮调用过的一个工具，保存下来供页面回看。
type Step struct {
	CallID      string   `json:"call_id"`
	Tool        string   `json:"tool"`
	ToolLabel   string   `json:"tool_label"`
	Arguments   string   `json:"arguments"`
	Status      string   `json:"status"`
	Summary     string   `json:"summary"`
	EvidenceIDs []string `json:"evidence_ids"`
}

// PartialPrefix 是阶段性答复（达到轮数或 token 上限）的开头。任务据此把运行记为“到达上限”。
const PartialPrefix = "> 本轮查询已达到"

// TurnResult 是一轮对话的结果。
type TurnResult struct {
	Answer string
	Steps  []Step
	// Partial 为 true 表示达到了步数上限，答复是根据已查到的结果给出的阶段性答复。
	Partial bool
	// Model 是本轮实际用的模型，Usage 是本轮消耗的 token（出错、停止时也有，统计到出错为止）。
	Model ModelChoice
	Usage Usage
	// Notice 是本地模型过了提醒线时的提醒（notice.go），对话服务附在答复末尾；没过线时为空。
	Notice string
}

// toolRecord 是一次工具调用的原始结果，达到步数上限时用来整理阶段性答复。
type toolRecord struct {
	label     string
	arguments string
	content   string
}

// Run 运行一轮对话：创建 Eino Agent，执行，并把过程中的进度通过 sink 推送出去。
func (r *Runner) Run(ctx context.Context, in TurnInput, sink event.Sink) (*TurnResult, error) {
	// 本轮开始时定下模型；中途在网页上切换模型，只影响下一轮。
	choice := in.Model
	if choice.Model == nil {
		choice = r.models.Pick(0)
	}
	chatModel := choice.Model
	if chatModel == nil {
		return &TurnResult{Model: choice}, errors.New("没有可用的模型，请到“设定 › 模型”里新增或修复一个模型")
	}
	instruction := buildInstruction(in.Project, in.Env, in.Scope, in.Tools, in.Language, time.Now()) + in.Memory + in.Attachments + in.Knowledge + in.Skills
	// 轮数上限：一直生效的交给 Eino（MaxIterations）；页面关了才生效的（Unattended）由下面的 guard 在调用模型前数。
	maxIterations := in.Limits.MaxIterations
	if maxIterations <= 0 || in.Limits.Unattended != nil {
		maxIterations = unlimitedIterations
	}
	// 工具结果太长时压缩较早的（单次长调查用，见 compact.go）。本地模型上下文短，预算不超过上下文长度的 40%。
	toolBudget := choice.BudgetFor(in.ToolResultTokens, toolResultShare)
	var handlers []adk.ChatModelAgentMiddleware
	if compactor := newToolResultCompactor(toolBudget, func(n int) {
		log.Printf("本轮工具结果超过 %d tokens，把较早的 %d 条换成了摘要", toolBudget, n)
	}); compactor != nil {
		handlers = append(handlers, compactor)
	}
	// 有上限时给模型套上调用前检查：再调用一次会超就不发，转去整理阶段性答复（见 budget.go）。
	// token 上限只管外部模型，本地模型不限 token、过了提醒线只提醒（notice.go）。
	tokenCap := in.Limits.MaxTokens
	if choice.Local {
		tokenCap = 0
	}
	callCap := 0
	if in.Limits.Unattended != nil {
		callCap = in.Limits.MaxIterations
	}
	agentModel := chatModel
	var guard *budgetGuard
	if tokenCap > 0 || callCap > 0 {
		guard = &budgetGuard{max: tokenCap, maxCalls: callCap, active: in.Limits.Unattended}
		agentModel = &budgetModel{inner: chatModel, guard: guard}
	}
	// 页面关了才生效的上限，到顶时在答复开头说清楚是哪种上限。
	limitNote := ""
	if in.Limits.Unattended != nil {
		limitNote = "，页面关掉后没人看着时的上限"
	}
	watch := newNoticeWatch(r.notice, choice.Local)
	// 同一个工具用同样的参数连续调用 3 次就不再执行，提醒模型换思路（repeat.go）。
	agentTools := guardRepeats(ctx, in.Tools.Tools)
	// 有迹象要先查知识库 / 官方手册时，前几次调用必须调用指定的工具（forced.go）。
	agentModel = newForcedToolModel(agentModel, in.ForceTools)
	// newAgent 创建本轮的 Agent。模型输出中断、接着问时（stream_resume.go）再创建一次，轮数上限扣掉已经用掉的。
	newAgent := func(iterations int) (adk.Agent, error) {
		agent, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
			Name:          "simpleops_assistant",
			Description:   prompts.Text("agent/description.md"),
			Instruction:   instruction,
			Model:         agentModel,
			ToolsConfig:   adk.ToolsConfig{ToolsNodeConfig: compose.ToolsNodeConfig{Tools: agentTools}},
			GenModelInput: plainModelInput,
			MaxIterations: iterations,
			Handlers:      handlers,
		})
		if err != nil {
			return nil, fmt.Errorf("创建 Agent 失败: %w", err)
		}
		return agent, nil
	}
	agent, err := newAgent(maxIterations)
	if err != nil {
		return nil, err
	}

	// 模型被限流、自动重试时推送提醒（llm 包在重试前调用），页面显示“模型繁忙，几秒后重试”。
	ctx = WithRetryNotice(ctx, func(attempt int, wait time.Duration, reason string) {
		sink(event.Event{Type: event.TypeRetrying, Data: event.Retrying{
			Attempt: attempt, WaitSeconds: int(wait.Round(time.Second) / time.Second), Reason: reason}})
	})
	// runCtx 用来在达到 token 上限时中止 Agent；用户点“停止”时，外层 ctx 被取消，runCtx 也随之取消。
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	messages := append(append([]*schema.Message{}, in.History...), schema.UserMessage(in.Question))
	// 每次 Agent 运行用自己的 context：模型输出中断、接着问时取消上一次运行（Eino 里还在跑的部分随之结束）。
	attemptCtx, cancelAttempt := context.WithCancel(runCtx)
	defer func() { cancelAttempt() }()
	runner := adk.NewRunner(attemptCtx, adk.RunnerConfig{Agent: agent, EnableStreaming: r.streaming})
	events := runner.Run(attemptCtx, messages)

	result := &TurnResult{Model: choice}
	// 返回前把本地模型的提醒交给调用方（对话服务附在答复末尾）。
	defer func() { result.Notice = watch.result() }()
	stepIndex := map[string]int{} // 工具调用 ID → result.Steps 里的下标
	var records []toolRecord      // 本轮每次工具调用的原始结果
	// transcript 是本轮已经完成的“带工具调用的模型输出”和对应的工具结果，接着问时接在 messages 后面（stream_resume.go）
	var transcript []*schema.Message
	iterations := 0 // 已经完成的“模型 → 一批工具调用”轮数
	resumes := 0    // 模型输出中断后接着问了几次

	// resume 在模型输出中断时调用：清掉断掉的半段，等一会儿，带着已经查到的结果重新开始一次 Agent 运行。
	// 返回 false 表示不再重试（次数用完、被停止、轮数用完）。
	resume := func(reason string, streamed bool) bool {
		if resumes >= int(streamRetryLimit.Load()) || iterations >= maxIterations {
			return false
		}
		resumes++
		wait := streamRetryWaits[resumes-1]
		cancelAttempt()
		// 先复制一份：下面会把 events 换成新一次运行的，后台排空的必须是旧的那个。
		old := events
		drainEvents(func() bool { _, ok := old.Next(); return ok })
		if streamed {
			sink(event.Event{Type: event.TypeDraftReset, Data: struct{}{}})
		}
		log.Printf("模型输出中断（%s），%s 后带着已有的 %d 次查询结果接着问（第 %d 次）", reason, wait, len(records), resumes)
		sink(event.Event{Type: event.TypeRetrying, Data: event.Retrying{
			Attempt: resumes, WaitSeconds: int(wait / time.Second), Reason: "模型输出中断（" + reason + "）"}})
		if !waitBeforeResume(runCtx, wait) {
			return false
		}
		next, err := newAgent(maxIterations - iterations)
		if err != nil {
			return false
		}
		attemptCtx, cancelAttempt = context.WithCancel(runCtx)
		runner := adk.NewRunner(attemptCtx, adk.RunnerConfig{Agent: next, EnableStreaming: r.streaming})
		input := append(append([]*schema.Message{}, messages...), transcript...)
		events = runner.Run(attemptCtx, input)
		return true
	}

	// stopAtLimit 在达到上限时调用：让模型根据已有结果给出阶段性答复。
	// 整理不出来（模型报错、思考完没写正文）时不让整轮失败：直接列出已经查到的结果。
	stopAtLimit := func(reason string) (*TurnResult, error) {
		cancelRun()
		answer, err := r.partialAnswer(ctx, chatModel, instruction, messages, records, reason, sink, &result.Usage, guard)
		if err != nil {
			log.Printf("已达到%s，整理阶段性答复失败，改为直接列出查到的结果：%v", reason, err)
			answer = listedFallback(reason, records, err, sink)
		}
		result.Answer, result.Partial = answer, true
		return result, nil
	}

	for {
		ev, ok := events.Next()
		if !ok {
			break
		}
		if ev.Err != nil {
			// 达到步数上限不算失败：已经查到的证据仍然有用，让模型据此先给出阶段性答复。
			if errors.Is(ev.Err, adk.ErrExceedMaxIterations) {
				return stopAtLimit(fmt.Sprintf("步数上限（%d 轮）", maxIterations))
			}
			// 再调用一次模型就会超过 token 上限或轮数上限（调用前检查拦下的，这次没有发出去）：同样给出阶段性答复。
			if errors.Is(ev.Err, errTokenBudget) {
				return stopAtLimit(fmt.Sprintf("token 上限（%d%s）", tokenCap, limitNote))
			}
			if errors.Is(ev.Err, errCallBudget) {
				return stopAtLimit(fmt.Sprintf("步数上限（%d 轮%s）", callCap, limitNote))
			}
			return result, fmt.Errorf("Agent 运行出错: %w", ev.Err)
		}
		if ev.Output == nil || ev.Output.MessageOutput == nil {
			continue
		}
		output := ev.Output.MessageOutput

		switch output.Role {
		case schema.Assistant:
			// 模型的输出：可能是“要调用工具”，也可能是最终答复。
			msg, streamed, err := readAssistantMessage(output, sink, &result.Usage)
			if err != nil {
				if reason := resumableReason(ctx, err); reason != "" {
					if resume(reason, streamed) {
						continue
					}
					// 接着问了几次还是断：有查询结果就整理阶段性答复，再不行保留已经写出的文字
					return r.giveUpAfterBreak(ctx, chatModel, instruction, messages, records, reason, contentOf(msg), err,
						sink, result, guard)
				}
				result.Answer = brokenAnswer(contentOf(msg), err)
				return result, err
			}
			result.Usage.Add(msg)
			watch.check(result.Usage, sink)
			if len(msg.ToolCalls) == 0 {
				result.Answer = msg.Content
				continue
			}
			transcript = append(transcript, msg)
			iterations++
			// 带工具调用的那段文字只是中间想法，不是最终答复，通知前端清空草稿。
			if streamed {
				sink(event.Event{Type: event.TypeDraftReset, Data: struct{}{}})
			}
			for _, call := range msg.ToolCalls {
				step := Step{
					CallID:    call.ID,
					Tool:      call.Function.Name,
					ToolLabel: in.Tools.Label(call.Function.Name),
					Arguments: call.Function.Arguments,
				}
				stepIndex[call.ID] = len(result.Steps)
				result.Steps = append(result.Steps, step)
				sink(event.Event{Type: event.TypeToolStart, Data: event.ToolStart{
					CallID: step.CallID, Tool: step.Tool, ToolLabel: step.ToolLabel, Arguments: step.Arguments,
				}})
			}

		case schema.Tool:
			// 工具的执行结果：解析出状态、摘要和证据编号，推送给前端。
			msg, err := output.GetMessage()
			if err != nil {
				return result, fmt.Errorf("读取工具结果失败: %w", err)
			}
			transcript = append(transcript, msg)
			var out tools.Output
			_ = json.Unmarshal([]byte(msg.Content), &out) // 解析失败时字段为空，不影响主流程

			i, known := stepIndex[msg.ToolCallID]
			if !known {
				i = len(result.Steps)
				result.Steps = append(result.Steps, Step{CallID: msg.ToolCallID, Tool: output.ToolName, ToolLabel: in.Tools.Label(output.ToolName)})
			}
			result.Steps[i].Status = out.Status
			result.Steps[i].Summary = out.Summary
			result.Steps[i].EvidenceIDs = out.EvidenceIDs
			records = append(records, toolRecord{
				label: result.Steps[i].ToolLabel, arguments: result.Steps[i].Arguments, content: msg.Content,
			})

			step := result.Steps[i]
			sink(event.Event{Type: event.TypeToolEnd, Data: event.ToolEnd{
				CallID: step.CallID, Tool: step.Tool, ToolLabel: step.ToolLabel,
				EvidenceIDs: step.EvidenceIDs, Status: step.Status, Summary: step.Summary,
			}})
			watch.check(result.Usage, sink)
		}
	}

	if strings.TrimSpace(result.Answer) == "" {
		return result, errors.New("模型没有给出答复")
	}
	return result, nil
}

// 阶段性答复里每次工具结果、以及全部工具结果最多带多少字符给模型，防止超出模型的上下文长度。
const (
	partialRecordChars = 3000
	partialTotalChars  = 40000
)

// partialAnswer 在达到步数上限时调用：不再给模型任何工具，把本轮已经查到的结果整理成文字交给它，
// 让它只根据这些结果回答，并说清楚还缺什么。答复开头由程序加上“阶段性答复”的提示。
//
// 为什么把工具结果转成文字，而不是原样接在对话后面？
// 原样接上需要带着“工具调用”消息，而这次调用不再提供工具，部分厂商的接口会因此报错；转成文字最稳妥。
//
// 有 token 上限（guard 不为空）时先估算这次调用：剩下的额度放得下就限制输出长度后调用；
// 放不下就不调用模型，直接列出已经查到的结果（见 listedAnswer），保证累计用量不超过上限。
func (r *Runner) partialAnswer(ctx context.Context, chatModel model.BaseChatModel, instruction string,
	messages []*schema.Message, records []toolRecord, reason string, sink event.Sink, usage *Usage,
	guard *budgetGuard) (string, error) {
	return r.answerFromRecords(ctx, chatModel, instruction, messages, records, partialNotice(reason), "本轮查询已经达到"+reason,
		sink, usage, guard)
}

// partialNotice 是阶段性答复开头给人看的说明。
func partialNotice(reason string) string {
	return fmt.Sprintf(PartialPrefix+"%s，下面是根据已经查到的结果给出的**阶段性答复**，可能不完整。"+
		"需要的话可以接着追问。\n\n", reason)
}

// listedFallback 在整理阶段性答复失败时调用：清掉写了一半的文字，开头照样是阶段性答复的说明，下面直接列出查到的结果。
func listedFallback(reason string, records []toolRecord, cause error, sink event.Sink) string {
	notice := partialNotice(reason)
	text := listedAnswer(fmt.Sprintf("模型没能整理出答复（%s）", shortError(cause)), records)
	sink(event.Event{Type: event.TypeDraftReset, Data: struct{}{}})
	sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: notice + text}})
	return notice + text
}

// shortError 把错误写成一行、最多 120 个字，放进给人看的说明里。
func shortError(err error) string {
	return truncateRunes(strings.Join(strings.Fields(err.Error()), " "), 120)
}

// answerFromRecords 是 partialAnswer 的实现，模型输出多次中断时也用它（giveUpAfterBreak）：
// notice 是答复开头给人看的说明，situation 是告诉模型“为什么不能再查了”的那半句话。
func (r *Runner) answerFromRecords(ctx context.Context, chatModel model.BaseChatModel, instruction string,
	messages []*schema.Message, records []toolRecord, notice, situation string, sink event.Sink, usage *Usage,
	guard *budgetGuard) (string, error) {

	// 之前推给前端的文字只是中间想法，先清空。
	sink(event.Event{Type: event.TypeDraftReset, Data: struct{}{}})
	sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: notice}})

	input := make([]*schema.Message, 0, len(messages)+2)
	input = append(input, schema.SystemMessage(instruction))
	input = append(input, messages...)
	input = append(input, schema.UserMessage(partialPrompt(situation, records)))

	// 有 token 上限时，限制这次的输出长度：正文 maxAnswerOutput，再给思考型模型留 answerThinkingRoom 的思考余量。
	var opts []model.Option
	if maxTokens := guard.tokenCap(); maxTokens > 0 {
		used := max(usage.Total(), guard.Used())
		room := maxTokens - used - guard.EstimateInput(input)
		if room < minAnswerOutput {
			text := listedAnswer("剩下的 token 额度不够让模型整理答复", records)
			sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: text}})
			return notice + text, nil
		}
		opts = append(opts, model.WithMaxTokens(min(room, maxAnswerOutput+answerThinkingRoom)))
	}

	var msg *schema.Message
	if r.streaming {
		stream, err := chatModel.Stream(ctx, input, opts...)
		if err != nil {
			return "", err
		}
		msg, _, err = readAssistantMessage(&adk.MessageVariant{IsStreaming: true, MessageStream: stream}, sink, usage)
		if err != nil {
			return "", err
		}
		usage.Add(msg)
	} else {
		var err error
		msg, err = chatModel.Generate(ctx, input, opts...)
		if err != nil {
			return "", err
		}
		usage.Add(msg)
		sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: msg.Content}})
	}
	if strings.TrimSpace(msg.Content) == "" {
		return "", fmt.Errorf("模型没有给出答复（%s）", finishReason(msg))
	}
	return notice + msg.Content, nil
}

// finishReason 写出模型这次为什么停（厂商返回的 finish_reason，例如 length 表示输出到了长度上限），没有时写“原因不明”。
func finishReason(msg *schema.Message) string {
	if msg != nil && msg.ResponseMeta != nil && msg.ResponseMeta.FinishReason != "" {
		return "结束原因 " + msg.ResponseMeta.FinishReason
	}
	return "原因不明"
}

// giveUpAfterBreak 在模型输出中断、接着问了几次还是断时调用，不让整轮白跑：
// 本轮有查询结果就让模型只根据这些结果整理一份阶段性答复（不再给工具，输出短得多）；
// 没有查询结果、或者整理也失败，就保存已经写出的文字（brokenAnswer）。两种情况都照常报错，页面上能看到断过。
func (r *Runner) giveUpAfterBreak(ctx context.Context, chatModel model.BaseChatModel, instruction string,
	messages []*schema.Message, records []toolRecord, reason, partial string, cause error, sink event.Sink,
	result *TurnResult, guard *budgetGuard) (*TurnResult, error) {
	if len(records) > 0 {
		notice := fmt.Sprintf("> 模型输出多次中断（%s），下面是根据已经查到的结果给出的**阶段性答复**，可能不完整。"+
			"需要的话可以接着追问。\n\n", reason)
		answer, err := r.answerFromRecords(ctx, chatModel, instruction, messages, records, notice,
			"模型输出多次中断（"+reason+"）", sink, &result.Usage, guard)
		if err == nil {
			result.Answer, result.Partial = answer, true
			return result, fmt.Errorf("模型输出多次中断，已根据查到的结果给出阶段性答复: %w", cause)
		}
		log.Printf("模型输出中断后整理阶段性答复也失败：%v", err)
	}
	result.Answer = brokenAnswer(partial, cause)
	return result, cause
}

// listedSummaryRunes 是程序列结果时每条摘要最多多少字：详细数字点证据编号看来源，这里只要一眼看懂查了什么、大概什么结果。
const listedSummaryRunes = 160

// listedAnswer 是模型整理不了答复时（剩下的 token 不够，或者模型报错、没写出正文），程序直接写的答复：
// 列出本轮每次查询的证据编号和摘要。不调用模型，所以不花 token；事实和编号都来自工具结果本身。
// why 是开头说明“为什么是程序列的”，例如“剩下的 token 额度不够让模型整理答复”。
//
// 每条写成“查了什么（工具）：要点”：模型给这次查询起的标题（例如“当前最近5分钟规则组漏评次数”）放在前面，
// 摘要压成一行、最多 listedSummaryRunes 字。12-19 的版本直接列工具结果的原文摘要，标签和 YAML 一长串，很难读。
func listedAnswer(why string, records []toolRecord) string {
	var b strings.Builder
	b.WriteString(why + "，下面直接列出本轮已经查到的结果（未经模型分析，点证据编号看详细数字）：\n\n")
	n := 0
	for _, rec := range records {
		var out tools.Output
		if json.Unmarshal([]byte(rec.content), &out) != nil {
			continue
		}
		ids := ""
		for _, id := range out.EvidenceIDs {
			ids += "[" + id + "]"
		}
		summary := strings.Join(strings.Fields(out.Summary), " ")
		if summary == "" {
			summary = out.Status
		}
		name := rec.label
		if title := recordTitle(rec.arguments); title != "" {
			name = title + "（" + rec.label + "）"
		}
		fmt.Fprintf(&b, "- %s：%s %s\n", name, truncateRunes(summary, listedSummaryRunes), ids)
		n++
	}
	if n == 0 {
		b.WriteString("- 本轮还没有查到任何结果。\n")
	}
	b.WriteString("\n需要结论的话，可以调高上限后重新运行，或在对话里接着追问。")
	return b.String()
}

// recordTitle 取出模型给这次查询起的标题（query_prometheus、run_command 等工具的 title 参数），没有时为空。
func recordTitle(arguments string) string {
	var args struct {
		Title string `json:"title"`
	}
	if json.Unmarshal([]byte(arguments), &args) != nil {
		return ""
	}
	return truncateRunes(strings.Join(strings.Fields(args.Title), " "), 60)
}

// partialPrompt 把本轮的工具结果写成一段提示，要求模型只根据这些结果作答（文字在 prompts/agent/partial-answer.tmpl）。
// situation 是“为什么不能再查了”，例如“本轮查询已经达到步数上限（20 轮）”。
// 每次结果最多 partialRecordChars 个字符，合计超过 partialTotalChars 时后面的省略。
func partialPrompt(situation string, records []toolRecord) string {
	type record struct {
		N                         int
		Label, Arguments, Content string
	}
	data := struct {
		Situation string
		Records   []record
		Omitted   int
	}{Situation: situation}
	total := 0
	for i, rec := range records {
		content := truncateRunes(rec.content, partialRecordChars)
		if total+len(content) > partialTotalChars {
			data.Omitted = len(records) - i
			break
		}
		total += len(content)
		data.Records = append(data.Records, record{N: i + 1, Label: rec.label, Arguments: rec.arguments, Content: content})
	}
	return prompts.Render("agent/partial-answer.tmpl", data)
}

// truncateRunes 把文字截到最多 n 个字符（按字符而不是字节，避免截断半个汉字）。
func truncateRunes(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	return string(runes[:n]) + "…（已截断）"
}

// readAssistantMessage 读取模型的一次输出。流式输出时边读边把文字推给前端。
// 第二个返回值表示是否已经向前端推送过文字。出错时第一个返回值是已经收到的部分（可能为 nil）。
//
// 思考型模型的输出先是思考过程（不显示），再是答复或工具调用。思考结束时推送 thinking_done 并把时长记进
// spent.Thinking：从开始读这次输出算起，到出第一个字、开始写工具调用，或者输出结束、中断为止。
// 从开始读算起而不是从第一段思考算起，是为了和页面上“模型正在思考 N 秒”的计时一致（那个从开始等模型算起）。
func readAssistantMessage(output *adk.MessageVariant, sink event.Sink, spent *Usage) (*schema.Message, bool, error) {
	if !output.IsStreaming {
		msg := output.Message
		if msg == nil {
			return nil, false, errors.New("模型返回了空消息")
		}
		if len(msg.ToolCalls) == 0 && msg.Content != "" {
			sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: msg.Content}})
			return msg, true, nil
		}
		return msg, false, nil
	}

	stream := output.MessageStream
	defer stream.Close()

	var chunks []*schema.Message
	streamed := false
	start := time.Now()
	thinking, thought := false, false // 这次调用思考过没有、思考是不是已经结束
	endThinking := func() {
		if !thinking || thought {
			return
		}
		thought = true
		d := time.Since(start)
		spent.Thinking += d
		sink(event.Event{Type: event.TypeThinkingDone, Data: event.ThinkingDone{DurationMS: d.Milliseconds()}})
	}
	// 输出结束、中断时还在思考（例如只想不写就断了），也把想过的时间记上
	defer endThinking()
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			// 断了也把已经收到的部分交回去：调用方据此保留已经写出的文字（stream_resume.go）
			var partial *schema.Message
			if len(chunks) > 0 {
				partial, _ = schema.ConcatMessages(chunks)
			}
			return partial, streamed, fmt.Errorf("读取模型输出失败: %w", err)
		}
		chunks = append(chunks, chunk)
		// 思考型模型先输出思考过程（不显示），告诉页面“模型在思考”，页面显示已经想了多少秒
		if !thinking && chunk.ReasoningContent != "" {
			thinking = true
			sink(event.Event{Type: event.TypeThinking, Data: struct{}{}})
		}
		if chunk.Content != "" || len(chunk.ToolCalls) > 0 {
			endThinking()
		}
		if chunk.Content != "" {
			sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: chunk.Content}})
			streamed = true
		}
	}
	if len(chunks) == 0 {
		return nil, streamed, errors.New("模型返回了空消息")
	}
	msg, err := schema.ConcatMessages(chunks)
	if err != nil {
		return nil, streamed, fmt.Errorf("拼接模型输出失败: %w", err)
	}
	return msg, streamed, nil
}

// plainModelInput 把系统提示词放在最前面，后面接对话消息。
//
// 为什么不用 Eino 的默认实现？默认实现在某些情况下会把提示词当作模板，
// 把 {xxx} 当成变量替换；而我们的提示词里有 PromQL（例如 {mode="idle"}），
// 被当成模板会出错。这里不做任何替换，原样使用。
func plainModelInput(_ context.Context, instruction string, input *adk.AgentInput) ([]adk.Message, error) {
	messages := make([]adk.Message, 0, len(input.Messages)+1)
	messages = append(messages, schema.SystemMessage(instruction))
	return append(messages, input.Messages...), nil
}

// WithTimeLimit 给没人看着的一次运行（任务、故障自动调查、开发助手起草）加上时长上限。
// 本地模型跑得慢、不按 token 收钱，不按时长掐断（返回的 ctx 只随 parent 结束），跑得久时由 LocalNotice 提醒；
// 轮数上限照常生效，它是没人看着时防止死循环的最后一道闸。
func WithTimeLimit(parent context.Context, limit time.Duration, local bool) (context.Context, context.CancelFunc) {
	if local || limit <= 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, limit)
}
