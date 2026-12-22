package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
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
//   - 没人看着的场景（告警自动调查、任务、开发助手起草）必须有轮数和时长上限：Background 为 true，上限从头到尾生效。
//     token 上限可以留空（用本地模型、不在乎 token 的人用不着它），那时靠轮数、时长和子 Agent 的上限兜住。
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
	// Background 为 true 表示从头到尾没人看着（任务、故障自动调查、开发助手起草），由对话服务的 AskWithLimits 填。
	// 单独标出来、不按“有没有上限”推断：任务的 token 上限可以留空（不限），留空时照样要按没人看着收紧工具、管住子 Agent。
	Background bool
	// Unattended 不为 nil 时，上面两项上限只在它返回 true（现在没人看着）时生效：网页回答用，
	// 页面关掉一段时间后返回 true，又有人打开看时返回 false。为 nil 时上限一直生效（任务、自动调查）。
	// 生效时按整次回答累计算：有人看着时用掉的轮数和 token 也算在内。
	Unattended func() bool
}

// AlwaysUnattended 表示这次运行从头到尾没人看着（任务、故障自动调查、开发助手起草）：标了 Background，
// 或者有上限、并且不是“页面关了才生效”的那种。
// 对话服务据此收紧工具（联网查资料要单独允许、默认只查本环境）、答复语言按环境设定。
func (l Limits) AlwaysUnattended() bool {
	return l.Unattended == nil && (l.Background || l.MaxIterations > 0 || l.MaxTokens > 0)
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

// PickQuery 返回和 answer 搭配的查询模型（设定里指定的，见 phased.go）；没设、模型来源不支持、
// 或者 answer 本身就是查询模型时返回零值，这一轮只用 answer 一个模型。
func (r *Runner) PickQuery(answer ModelChoice) ModelChoice {
	source, ok := r.models.(QuerySource)
	if !ok || answer.Model == nil {
		return ModelChoice{}
	}
	return source.QueryChoice(answer.ID)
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
	// Model 是本轮用的模型（对话服务用 Runner.Pick 取得）；为空时用默认模型。设了 QueryModel 时它只写结论。
	Model ModelChoice
	// QueryModel 是查询模型（phased.go）：查的每一步用它，写结论用 Model。Model 为 nil 表示没设，只用一个模型。
	QueryModel ModelChoice
	// Language 是答复用什么语言（见 AnswerLanguage）：有人提问时跟着提问的语言走，没人提问时用环境的设定。
	Language AnswerLanguage
	// ForceTools 是本轮前几次调用模型时必须调用的工具（见 forced.go）：第 i 次调用模型时强制调用第 i 个。
	// 对话服务在“有迹象要查知识库 / 官方手册”时填，例如 [search_knowledge] 或 [search_knowledge, read_simpleops_docs]。
	// 本轮没有这个工具时跳过；模型接口不支持指定工具时退回让模型自己决定。
	ForceTools []string
	// Team 是多 Agent 的设置（team.go）：环境的“允许派子 Agent”开关关掉时为零值，和 rc.17 一样只有一个 Agent。
	Team TeamOptions
	// Live 是回答途中从页面来的输入（插话、回答询问卡片，见 live.go）；没人看着的回答（任务、自动调查）为 nil。
	Live *Live
	// Trace 是本轮的运行记录（trace.go），为 nil 时不记。
	Trace *Trace
	// Recorder 是本轮的证据记录器（和工具里的是同一个）：核对子 Agent 报告里的证据编号用，为 nil 时不核对。
	Recorder *evidence.Recorder
	// Resume 是续查用的检查点（resume.go）：上一段调查到上限停下时存的，这一段接着查、同样的查询直接给上次的结果。
	Resume *Checkpoint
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
	// Truncated 为 true 表示答复写到了模型一次能输出的长度上限，后面没写完。答复末尾已经注明，页面上给“接着写”。
	Truncated bool
	// Model 是本轮实际用的模型，Usage 是本轮消耗的 token（出错、停止时也有，统计到出错为止）。
	Model ModelChoice
	Usage Usage
	// QueryModel 是本轮的查询模型（没设时 Model 为 nil）；它的用量在 Usage.Query 里。
	QueryModel ModelChoice
	// Notice 是本地模型过了提醒线时的提醒（notice.go），对话服务附在答复末尾；没过线时为空。
	Notice string
	// Checkpoint 是到上限停下时存的进度（resume.go），对话服务存在这条答复上，点“接着查”时放回 TurnInput.Resume。
	Checkpoint *Checkpoint
	// TeamUsed 表示这一轮派过子 Agent。
	TeamUsed bool
	// Agents 是这一轮每个子 Agent 答完时的样子（存进运行记录，之后可以重启，restart.go）。
	Agents []AgentSnapshot
}

// setPartial 换成另外整理的阶段性答复。之前那份可能停在长度上限（Truncated），新的这份不是，不能还带着它的“没写完”。
func (r *TurnResult) setPartial(answer string) {
	r.Answer, r.Partial, r.Truncated = answer, true, false
}

// toolRecord 是一次工具调用的原始结果，达到步数上限时用来整理阶段性答复。
type toolRecord struct {
	tool      string // 工具名（子 Agent 的报告没有）；续查时据此把结果放回查询缓存（resume.go）
	label     string
	arguments string
	content   string
}

// localTimes 把“之前那些是什么时候查的”换成环境的时区：写给模型的当前时间（clockNote）是这个时区，
// 服务器自己的时区可能不一样，不换的话模型会把几小时前的结果当成别的时间查的。
func (in *TurnInput) localTimes() {
	in.Team.PriorAgents = slices.Clone(in.Team.PriorAgents)
	for i := range in.Team.PriorAgents {
		in.Team.PriorAgents[i].At = envTime(in.Env, in.Team.PriorAgents[i].At)
	}
	if in.Resume != nil {
		resume := *in.Resume
		resume.At = envTime(in.Env, resume.At)
		in.Resume = &resume
	}
}

// Run 运行一轮对话：创建 Eino Agent，执行，并把过程中的进度通过 sink 推送出去。
// 返回的错误是给人看的：什么原因、下一步怎么办，后面附原文（explain.go）。
func (r *Runner) Run(ctx context.Context, in TurnInput, sink event.Sink) (*TurnResult, error) {
	result, err := r.run(ctx, in, sink)
	return result, explain(err)
}

func (r *Runner) run(ctx context.Context, in TurnInput, sink event.Sink) (_ *TurnResult, err error) {
	// 本轮开始时定下模型；中途在网页上切换模型，只影响下一轮。
	choice := in.Model
	if choice.Model == nil {
		choice = r.models.Pick(0)
	}
	chatModel := choice.Model
	if chatModel == nil {
		return &TurnResult{Model: choice}, errors.New("没有可用的模型，请到“设定 › 模型”里新增或修复一个模型")
	}
	in.localTimes()
	now := time.Now()
	instruction := buildInstruction(in.Project, in.Env, in.Scope, in.Tools, in.Language, now) + in.Memory + in.Attachments + in.Knowledge + in.Skills
	// 整理阶段性答复时不再给工具，换成精简的系统提示词（没有工具目录和“怎么查”的规则，也不带技能的排查步骤），
	// 把额度留给写结论；记忆、附件和之前查到的资料和问题有关，照样带上。
	answerInstruction := buildAnswerInstruction(in.Project, in.Env, in.Scope, in.Language, now) + in.Memory + in.Attachments + in.Knowledge
	// 轮数上限：一直生效的交给 Eino（MaxIterations）；页面关了才生效的（Unattended）由下面的 guard 在调用模型前数。
	maxIterations := in.Limits.MaxIterations
	if maxIterations <= 0 || in.Limits.Unattended != nil {
		maxIterations = unlimitedIterations
	}
	// 工具结果太长时压缩较早的（单次长调查用，见 compact.go）。本地模型上下文短，预算不超过上下文长度的 40%。
	toolBudget := choice.BudgetFor(in.ToolResultTokens, toolResultShare)
	handlers := []adk.ChatModelAgentMiddleware{newArgsFixer()} // 写坏的工具参数不再发给模型（tool_errors.go）
	if compactor := newToolResultCompactor(toolBudget, func(n int) {
		log.Printf("本轮工具结果超过 %d tokens，把较早的 %d 条换成了摘要", toolBudget, n)
	}); compactor != nil {
		handlers = append(handlers, compactor)
	}
	// 接的 MCP 工具多、启用了工具目录时，每次调用模型只带已经加载的工具说明（toolselect.go）
	if selector := newToolSelector(in.Tools); selector != nil {
		handlers = append(handlers, selector)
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
	queryModel := in.QueryModel.Model // 查询模型（phased.go），nil 表示只用一个模型
	var guard *budgetGuard
	if tokenCap > 0 || callCap > 0 {
		guard = &budgetGuard{max: tokenCap, maxCalls: callCap, active: in.Limits.Unattended}
		agentModel = &budgetModel{inner: chatModel, guard: guard}
		if queryModel != nil {
			// 同一个 guard：每一步照样先检查放不放得下“这一次 + 最后的结论”。本地的查询模型不按 token 收钱，
			// 它的用量不算进上限（free），上限只管写结论的外部模型。
			queryModel = &budgetModel{inner: queryModel, guard: guard, free: in.QueryModel.Local}
		}
	}
	// 设了查询模型时：查的每一步用它，要写答复时改由 agentModel（强模型）写（phased.go）
	agentModel = newPhasedModel(queryModel, agentModel)
	phased, _ := agentModel.(*phasedModel)
	// 页面关了才生效的上限，到顶时在答复开头说清楚是哪种上限。
	limitNote := ""
	if in.Limits.Unattended != nil {
		limitNote = "，页面关掉后没人看着时的上限"
	}
	watch := newNoticeWatch(r.notice, choice.Local)
	// 同一个工具用同样的参数连续调用 3 次就不再执行，提醒模型换思路（repeat.go）。
	agentTools := guardRepeats(ctx, in.Tools.Tools)
	// 多 Agent 和人机协作（collab.go）：派活工具、询问卡片、插话、共用查询缓存；开关关掉时什么都不加。
	collab := r.setupCollab(ctx, in, choice, guard, tokenCap, sink)
	if collab.cache != nil {
		collab.seedResume(in.Resume)
		agentTools = guardRepeats(ctx, withCache(ctx, in.Tools.Tools, collab.cache, func(_ context.Context, name, args, note string) {
			in.Trace.Add(TraceNode{Kind: TraceNote, Agent: MainAgent, Tool: name, Arguments: args, Text: note})
		}))
	}
	agentTools = append(agentTools, collab.tools...)
	instruction += collab.prompt + in.Resume.prompt()
	handlers = append(handlers, collab.handlers...)
	// 记下每次调用模型的完整输入和输出：模型输出中断、答复写完还要接着干时从这里接（desk.go）
	tap := newStateTap()
	handlers = append(handlers, tap)
	// 复核员的证据清单：续查带进来的 + 主管最近一次调用模型时看到的查询结果 + 子 Agent 查到的（都并发安全，review.go）
	if rd := collab.review; rd != nil {
		rd.evidence = func() []toolRecord {
			list := append(in.Resume.records(), supervisorRecords(tap.input(), in.Tools.Label)...)
			if collab.team != nil {
				list = append(list, collab.team.records()...)
			}
			return list
		}
		rd.conversation = tap.conversation
	}
	prompt := promptVersion(instruction)
	superID := in.Trace.Add(TraceNode{Kind: TraceAgent, Agent: MainAgent, Role: RoleSupervisor, Title: "主管", Status: agentRunning,
		Model: choice.Name, PromptVersion: prompt})
	callStart := in.Trace.Elapsed()
	desk, tm := collab.desk, collab.team
	// 有迹象要先查知识库 / 官方手册时，前几次调用必须调用指定的工具（forced.go）。
	agentModel = newForcedToolModel(agentModel, in.ForceTools)
	// 子 Agent 还在跑、有没看的新进展、还该先交复核时，主管这一次写的字先攒着（hold.go）
	agentModel = newHoldModel(agentModel, func(input []*schema.Message) bool {
		return desk.busy() || collab.review.due(countQueries(input))
	})
	// newAgent 创建本轮的 Agent。模型输出中断、接着问时（stream_resume.go）再创建一次，轮数上限扣掉已经用掉的。
	// 调了不存在的工具：告诉模型能用哪些，不中断整轮（tool_errors.go）
	unknownTool, existing := unknownToolHandler(ctx, agentTools, in.Tools), toolNames(ctx, agentTools)
	wrongCalls := newWrongCallStopper(existing) // 一直叫不对就停
	handlers = append(handlers, wrongCalls)
	newAgent := func(iterations int) (adk.Agent, error) {
		agent, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
			Name:        "simpleops_assistant",
			Description: prompts.Text("agent/description.md"),
			Instruction: instruction,
			Model:       agentModel,
			ToolsConfig: adk.ToolsConfig{ToolsNodeConfig: compose.ToolsNodeConfig{Tools: agentTools, UnknownToolsHandler: unknownTool,
				ToolCallMiddlewares: []compose.ToolMiddleware{toolFailures()}}},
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
	runCtx, stopRun := context.WithCancelCause(ctx)
	cancelRun := func() { stopRun(nil) }
	defer cancelRun()
	// 有时长上限的运行（任务、自动调查）快到点时停止继续查，留时间写阶段性答复（timelimit.go）。
	// clock 顺便看着推给页面的文字：正在写答复时让它写完。
	limitTime := timeLimitFrom(ctx)
	clock := limitTime.watch(runCtx, stopRun)
	sink = clock.follow(sink)

	// 当前时间接在问题后面、不放系统提示词里（clockNote），提示词开头每轮都一样，厂商的提示词缓存才吃得上
	messages := append(append([]*schema.Message{}, in.History...), schema.UserMessage(in.Question+clockNote(in.Env, now)))
	// 每次 Agent 运行用自己的 context：模型输出中断、接着问时取消上一次运行（Eino 里还在跑的部分随之结束）。
	// 每次运行也有自己的 holdQueue（hold.go）。
	var attemptCtx context.Context
	var holds *holdQueue
	newAttempt := func() context.CancelFunc {
		ctx, cancel := context.WithCancel(runCtx)
		holds = &holdQueue{}
		attemptCtx = withHoldQueue(ctx, holds)
		return cancel
	}
	cancelAttempt := newAttempt()
	defer func() { cancelAttempt() }()
	runner := adk.NewRunner(attemptCtx, adk.RunnerConfig{Agent: agent, EnableStreaming: r.streaming})
	events := runner.Run(attemptCtx, messages)

	result := &TurnResult{Model: choice, QueryModel: in.QueryModel}
	// 返回前把本地模型的提醒交给调用方（对话服务附在答复末尾），并把查询模型没用上的答复的用量并进来。
	defer func() {
		result.Notice = watch.result()
		if phased != nil {
			result.Usage.merge(phased.discardedUsage())
		}
	}()
	// 返回前停掉还在跑的子 Agent，把它们的用量并进本轮；没人回答的卡片标成“没人回答”。
	defer func() {
		why := turnEndReason(ctx, err)
		if tm != nil {
			tm.stopAll(why)
			result.Usage.merge(tm.usage())
			result.TeamUsed = tm.dispatched() > 0
			result.Agents = tm.snapshots()
		}
		desk.expireCards()
		result.Usage.merge(collab.review.spent())
		in.Trace.Update(superID, func(n *TraceNode) {
			n.Status = agentDone
			switch {
			case ctx.Err() != nil && !timeUp(ctx):
				n.Status, n.Error = agentStopped, why
			case err != nil:
				n.Status, n.Error = agentError, truncateRunes(explain(err).Error(), traceTextRunes)
			}
			n.DurationMS = in.Trace.Elapsed() - n.StartMS
		})
	}()
	stepIndex := map[string]int{}     // 工具调用 ID → result.Steps 里的下标
	traceIndex := map[string]string{} // 工具调用 ID → 运行记录节点
	// 本轮每次工具调用的原始结果；续查时先放上一轮查到的（resume.go）
	records := in.Resume.records()
	// transcript 是本轮已经完成的“带工具调用的模型输出”和对应的工具结果，接着问时接在 messages 后面（stream_resume.go）
	var transcript []*schema.Message
	iterations := 0  // 已经完成的“模型 → 一批工具调用”轮数
	resumes := 0     // 模型输出中断后接着问了几次
	lastFinish := "" // 写答复那次调用为什么停的（厂商报告的结束原因）

	// restartAttempt 结束上一次 Agent 运行的 context，换一个新的（接着问、答完接着干时用）。
	restartAttempt := func() {
		cancelAttempt()
		cancelAttempt = newAttempt()
	}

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
		cancelAttempt = newAttempt()
		runner := adk.NewRunner(attemptCtx, adk.RunnerConfig{Agent: next, EnableStreaming: r.streaming})
		input := append(append([]*schema.Message{}, messages...), transcript...)
		if last := tap.input(); len(last) > 0 {
			// 有中途插进来的话（插话、子 Agent 的报告）时，transcript 里没有它们：从断掉的那次调用的输入接着问
			input = last
		}
		events = runner.Run(attemptCtx, input)
		return true
	}

	// allRecords 是主管和子 Agent 一共查到的结果（整理阶段性答复、存进度用）。
	allRecords := func(reason string) []toolRecord {
		if tm == nil {
			return records
		}
		tm.stopAll(reason)
		return append(append([]toolRecord(nil), records...), tm.records()...)
	}

	// stopAtLimit 在达到上限时调用：让模型根据已有结果给出阶段性答复。
	// 整理不出来（模型报错、思考完没写正文）时不让整轮失败：直接列出已经查到的结果。
	// 停下时把进度存成检查点（resume.go）：上限调高后点“接着查”，从这里接着走、不重查。
	stopAtLimit := func(reason string) (*TurnResult, error) {
		cancelRun()
		all := allRecords("整轮回答到了" + reason + "，不再继续查")
		answer, err := r.partialAnswer(ctx, chatModel, answerInstruction, messages, all, toolBudget, reason, sink, &result.Usage, guard)
		if err != nil {
			log.Printf("已达到%s，整理阶段性答复失败，改为直接列出查到的结果：%v", reason, err)
			answer = listedFallback(reason, all, err, sink)
		}
		result.setPartial(answer)
		result.Checkpoint = buildCheckpoint(in.Question, reason, all, tm, desk, answer)
		return result, nil
	}
	// cardTimeout 在询问卡片等了太久（cardWaitLimit）还没人回答时调用：不再调用模型，程序列出已经查到的结果，进度照样存着。
	cardTimeout := func() (*TurnResult, error) {
		cancelRun()
		reason := "询问卡片等了 24 小时没人回答"
		all := allRecords(reason + "，整轮回答停了")
		notice := partialNotice(reason)
		text := listedAnswer("询问卡片一直没人回答，没有再调用模型", all)
		sink(event.Event{Type: event.TypeDraftReset, Data: struct{}{}})
		sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: notice + text}})
		result.setPartial(notice + text)
		result.Checkpoint = buildCheckpoint(in.Question, reason, all, tm, desk, result.Answer)
		return result, nil
	}
	// stopAtTime 在快到时长上限、停止继续查以后调用。written 是停下时已经写出来的答复（正在写就写到最后一刻，通常为空）。
	stopAtTime := func(written string) (*TurnResult, error) {
		reason := limitTime.reason()
		all := allRecords("整轮回答到了" + reason + "，不再继续查")
		if len(all) == 0 && written == "" {
			return result, &ExplainedError{Reason: "到了" + reason + "，还没有查到任何结果", Advice: "可以把时长上限调大；模型很慢的话换一个快的"}
		}
		if written == "" {
			return stopAtLimit(reason)
		}
		cancelRun()
		result.setPartial(partialNotice(reason) + written + timeUpNote)
		result.Checkpoint = buildCheckpoint(in.Question, reason, all, tm, desk, result.Answer)
		return result, nil
	}
	followUps := 0 // 答复写完以后又有新进展（子 Agent 的报告、插话、卡片的回答），接着干了几次

	// shown：result.Answer 是不是已经推给页面了（攒着的最终答复在这一轮收尾、确定不再重写时推出去）
	shown := true
	showAnswer := func() {
		if !shown && result.Answer != "" {
			sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: result.Answer}})
		}
		shown = true
	}

	for {
		for {
			ev, ok := events.Next()
			if !ok {
				break
			}
			if ev.Err != nil && clock.up(runCtx) {
				return stopAtTime("")
			}
			if ev.Err != nil {
				// 询问卡片等了太久没人回答：不再调用模型，列出查到的结果（进度存着）
				if errors.Is(ev.Err, errCardTimeout) {
					return cardTimeout()
				}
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
				// 连着几轮都叫错工具，提醒了也改不过来（tool_errors.go）：查到过东西的给阶段性答复，没有就说明原因
				if errors.Is(ev.Err, errWrongCalls) {
					if len(allRecords("主管 Agent 连着几次叫错工具，整轮回答停了")) == 0 {
						return result, wrongCalls.explain()
					}
					return stopAtLimit(fmt.Sprintf("连续叫错工具的上限（%d 次）", maxWrongRounds))
				}
				return result, ev.Err
			}
			if ev.Output == nil || ev.Output.MessageOutput == nil {
				continue
			}
			output := ev.Output.MessageOutput

			switch output.Role {
			case schema.Assistant:
				// 模型的输出：可能是“要调用工具”，也可能是最终答复。
				// 这次的字攒不攒，调用模型时已经定了（hold.go）
				var hold func(string)
				if holds.pop() {
					hold = clock.count // 攒着的字页面上看不到，计时的照样要知道正在写
				}
				msg, streamed, err := readAssistantMessage(output, sink, &result.Usage, hold)
				if err != nil && clock.up(runCtx) {
					if output.IsStreaming {
						result.Usage.addBroken(ctx, instruction, append(append([]*schema.Message{}, messages...), transcript...), agentTools, msg, false)
					}
					return stopAtTime(writtenAnswer(msg))
				}
				if err != nil {
					if output.IsStreaming { // 流读到一半断了：厂商照样计费，记进用量（拿不到厂商的数就估算，见 failed_usage.go）
						result.Usage.addBroken(ctx, instruction, append(append([]*schema.Message{}, messages...), transcript...), agentTools, msg, false)
					}
					if reason := resumableReason(ctx, err); reason != "" {
						if resume(reason, streamed) {
							continue
						}
						// 接着问了几次还是断：有查询结果就整理阶段性答复，再不行保留已经写出的文字
						return r.giveUpAfterBreak(ctx, chatModel, answerInstruction, messages,
							allRecords("主管 Agent 的模型输出多次中断，整轮回答停了："+reason), toolBudget, reason, contentOf(msg), err,
							sink, result, guard)
					}
					result.Answer = brokenAnswer(contentOf(msg), err)
					return result, err
				}
				result.Usage.Add(msg)
				watch.check(result.Usage, sink)
				in.Trace.Add(supervisorModelNode(msg, choice, in.QueryModel, prompt, callStart, in.Trace.Elapsed()))
				if len(msg.ToolCalls) == 0 {
					// 快到 token 上限时这一次的输出被限制过（budget.go），又写到了长度上限：额度不够再查了，
					// 不是模型认为查完了。写了一半的文字不能当答复，转去整理阶段性答复。
					if guard.cutShort(msg) {
						return stopAtLimit(fmt.Sprintf("token 上限（%d%s）", tokenCap, limitNote))
					}
					result.Answer, result.Truncated, lastFinish = msg.Content, cutAtLimit(msg), finishReason(msg)
					// 攒着的最终答复：子 Agent 都交了、没有新进展了就推出去；还有就先不推，等这一轮确定不再重写（showAnswer）
					shown = streamed || msg.Content == ""
					if !shown && !desk.busy() {
						showAnswer()
					}
					continue
				}
				transcript = append(transcript, msg)
				iterations++
				clock.idle()
				// 带工具调用的那段文字只是中间想法，不是最终答复，通知前端清空草稿。
				if streamed {
					sink(event.Event{Type: event.TypeDraftReset, Data: struct{}{}})
				}
				for _, call := range msg.ToolCalls {
					traceIndex[call.ID] = in.Trace.Add(TraceNode{Kind: TraceTool, Agent: MainAgent, Tool: call.Function.Name, CallID: call.ID,
						Title: collabLabelOr(call.Function.Name, in.Tools.Label), Arguments: call.Function.Arguments, Status: "running",
						StartMS: in.Trace.Elapsed()})
					// 协作工具（派活、等报告、发消息、问人、列计划）不算“查询步骤”：不进步骤列表，页面上由小字提示显示
					if IsCollabTool(call.Function.Name) && existing[call.Function.Name] {
						continue
					}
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
					if !existing[step.Tool] { // 没有这个工具：Eino 不推它的结果，这里直接标成没有执行
						out := missingTool(step.Tool)
						saved := &result.Steps[stepIndex[call.ID]]
						saved.Status, saved.Summary, saved.EvidenceIDs = out.Status, out.Summary, out.EvidenceIDs
						transcript = append(transcript, schema.ToolMessage(jsonText(out), call.ID, schema.WithToolName(step.Tool)))
						in.Trace.Update(traceIndex[call.ID], func(n *TraceNode) { n.Status, n.Text = out.Status, out.Summary })
						sink(event.Event{Type: event.TypeToolEnd, Data: event.ToolEnd{CallID: step.CallID, Tool: step.Tool,
							ToolLabel: step.ToolLabel, EvidenceIDs: out.EvidenceIDs, Status: out.Status, Summary: out.Summary}})
					}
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
				in.Trace.Update(traceIndex[msg.ToolCallID], func(n *TraceNode) {
					n.Status, n.Evidence, n.ResultChars = out.Status, out.EvidenceIDs, len([]rune(msg.Content))
					if n.Status == "" {
						n.Status = "ok"
					}
					n.Text = firstNonEmptyText(out.Summary, msg.Content)
					n.DurationMS = in.Trace.Elapsed() - n.StartMS
				})
				callStart = in.Trace.Elapsed()
				if IsCollabTool(output.ToolName) {
					continue
				}

				i, known := stepIndex[msg.ToolCallID]
				if !known {
					i = len(result.Steps)
					result.Steps = append(result.Steps, Step{CallID: msg.ToolCallID, Tool: output.ToolName, ToolLabel: in.Tools.Label(output.ToolName)})
				}
				result.Steps[i].Status = out.Status
				result.Steps[i].Summary = out.Summary
				result.Steps[i].EvidenceIDs = out.EvidenceIDs
				records = append(records, toolRecord{
					tool: result.Steps[i].Tool, label: result.Steps[i].ToolLabel, arguments: result.Steps[i].Arguments, content: msg.Content,
				})

				step := result.Steps[i]
				sink(event.Event{Type: event.TypeToolEnd, Data: event.ToolEnd{
					CallID: step.CallID, Tool: step.Tool, ToolLabel: step.ToolLabel,
					EvidenceIDs: step.EvidenceIDs, Status: step.Status, Summary: step.Summary,
				}})
				watch.check(result.Usage, sink)
			}
		}
		if strings.TrimSpace(result.Answer) == "" && clock.up(runCtx) {
			return stopAtTime("")
		}
		// 答复写完了，但还有没了结的事（在跑的子 Agent、等回答的卡片、刚收到的插话）：等新进展，带着它接着干（重写答复）。
		if strings.TrimSpace(result.Answer) == "" || !desk.outstanding() || followUps >= maxFollowUps || iterations >= maxIterations {
			showAnswer()
			break
		}
		clock.idle()
		unread := desk.busy()
		text, err := desk.waitAll(runCtx)
		if err != nil && clock.up(runCtx) {
			if unread { // 写好的答复里没有这些子 Agent 查到的东西：连它们查到的一起重新整理
				return stopAtTime("")
			}
			showAnswer()
			break
		}
		if errors.Is(err, errCardTimeout) {
			// 答复已经写好了，只是卡片一直没人回答：保留答复，说明一句，不再调用模型
			showAnswer()
			result.Answer += "\n\n" + cardTimeoutNote
			sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: "\n\n" + cardTimeoutNote}})
			break
		}
		if err != nil || text == "" {
			showAnswer()
			if err != nil && !errors.Is(err, errNothingToWait) {
				return result, err
			}
			break
		}
		followUps++
		in.Trace.Add(TraceNode{Kind: TraceNote, Agent: MainAgent, Text: "答复写完以后又有新进展，带着它接着干：" + updatesSummary(text)})
		// 攒着没推出去的答复直接作废，页面上没有可清的
		if shown {
			sink(event.Event{Type: event.TypeDraftReset, Data: struct{}{}})
		}
		shown = true
		next, err := newAgent(maxIterations - iterations)
		if err != nil {
			return result, err
		}
		restartAttempt()
		input := append(tap.conversation(), schema.UserMessage(updatesNote+text+followUpNote))
		result.Answer, result.Truncated = "", false // 重写的那次可能停在上限，不能还带着旧答复的“没写完”
		events = adk.NewRunner(attemptCtx, adk.RunnerConfig{Agent: next, EnableStreaming: r.streaming}).Run(attemptCtx, input)
	}

	if strings.TrimSpace(result.Answer) == "" {
		return r.answerAfterSilence(ctx, chatModel, answerInstruction, messages,
			allRecords("主管 Agent 没写出答复，按已经查到的结果整理"), toolBudget, lastFinish, sink, result, guard)
	}
	if result.Truncated {
		result.Answer += truncatedNote
		sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: truncatedNote}})
	}
	// 复核在写答复之前做（review.go）：写完以后不再复核、不再整份重写。该交没交的，在运行记录里记一笔。
	if rd := collab.review; rd != nil && rd.reviewed() == 0 && rd.wanted(len(result.Steps)) {
		in.Trace.Add(TraceNode{Kind: TraceNote, Agent: MainAgent, Text: "这一轮查得多，主管没交复核员就写了答复"})
	}
	return result, nil
}

// maxFollowUps 是答复写完以后最多再接着干几次（每次是一批新进展：子 Agent 的报告、插话、卡片的回答）。
const maxFollowUps = 8

// followUpNote 接在新进展后面，告诉主管刚才的答复要重写。
const followUpNote = "\n\n（你上面的答复写完以后又有了这些新进展。结合它们接着干：需要的话继续查、等子 Agent，最后重新写一份完整的最终答复，" +
	"不要只写补充部分。）"

// cardTimeoutNote 是答复写完了、询问卡片一直没人回答时附在答复末尾的说明。
const cardTimeoutNote = "> 询问卡片等了 24 小时没人回答，按上面的答复结束；需要的话可以接着追问。"

// supervisorModelNode 是主管一次调用模型在运行记录里的节点：用的哪个模型（查询模型还是写答复的模型）、
// 提示词版本、token、思考过程和输出。
func supervisorModelNode(msg *schema.Message, choice, query ModelChoice, prompt string, start, now int64) TraceNode {
	name := choice.Name
	if fromQuery(msg) && query.Name != "" {
		name = query.Name
	}
	in, out := usageOf(msg)
	return TraceNode{Kind: TraceModel, Agent: MainAgent, Model: name, PromptVersion: prompt, InputTokens: in, OutputTokens: out,
		CachedTokens: cachedOf(msg), StartMS: start, DurationMS: now - start, Reasoning: msg.ReasoningContent, Text: msg.Content}
}

// collabLabelOr 是工具在运行记录里的中文名：协作工具用 collabLabels，查询工具用工具目录里的名字。
func collabLabelOr(name string, label func(string) string) string {
	if l, ok := collabLabels[name]; ok {
		return l
	}
	return label(name)
}

// partialAnswer 在达到步数上限时调用：不再给模型任何工具，把本轮已经查到的结果整理成文字交给它，
// 让它只根据这些结果回答，并说清楚还缺什么。答复开头由程序加上“阶段性答复”的提示。
//
// 为什么把工具结果转成文字，而不是原样接在对话后面？
// 原样接上需要带着“工具调用”消息，而这次调用不再提供工具，部分厂商的接口会因此报错；转成文字最稳妥。
//
// 有 token 上限（guard 不为空）时先估算这次调用：剩下的额度放得下就限制输出长度后调用；
// 放不下就不调用模型，直接列出已经查到的结果（见 listedAnswer），保证累计用量不超过上限。
func (r *Runner) partialAnswer(ctx context.Context, chatModel model.BaseChatModel, instruction string,
	messages []*schema.Message, records []toolRecord, resultTokens int, reason string, sink event.Sink, usage *Usage,
	guard *budgetGuard) (string, error) {
	// 一条结果都还没查到就到了 token 上限：没有可整理的，不再花 token 调用模型，直接说明上限太小、建议调到多少。
	if len(records) == 0 && strings.HasPrefix(reason, "token 上限") && guard.tokenCap() > 0 {
		notice := partialNotice(reason)
		text := guard.tooSmallNote()
		sink(event.Event{Type: event.TypeDraftReset, Data: struct{}{}})
		sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: notice + text}})
		return notice + text, nil
	}
	return r.answerFromRecords(ctx, chatModel, instruction, messages, records, resultTokens, partialNotice(reason), "本轮查询已经达到"+reason,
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
	text := listedAnswer(fmt.Sprintf("模型没能整理出答复（%s）", errorReason(cause)), records)
	sink(event.Event{Type: event.TypeDraftReset, Data: struct{}{}})
	sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: notice + text}})
	return notice + text
}

// answerFromRecords 是 partialAnswer 的实现，模型输出多次中断时也用它（giveUpAfterBreak）：
// notice 是答复开头给人看的说明，situation 是告诉模型“为什么不能再查了”的那半句话。
// resultTokens 是查询结果最多带多少 token（本地模型上下文短时更少），0 表示用默认的（partial.go）。
func (r *Runner) answerFromRecords(ctx context.Context, chatModel model.BaseChatModel, instruction string,
	messages []*schema.Message, records []toolRecord, resultTokens int, notice, situation string, sink event.Sink, usage *Usage,
	guard *budgetGuard) (string, error) {

	// 之前推给前端的文字只是中间想法，先清空。
	sink(event.Event{Type: event.TypeDraftReset, Data: struct{}{}})
	sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: notice}})

	input := make([]*schema.Message, 0, len(messages)+2)
	input = append(input, schema.SystemMessage(instruction))
	input = append(input, messages...)
	input = append(input, schema.UserMessage(partialPrompt(situation, records, guard.resultRoom(input, resultTokens))))

	// 有 token 上限时，限制这次的输出长度：正文 maxAnswerOutput，再给思考型模型留 answerThinkingRoom 的思考余量。
	var opts []model.Option
	if maxTokens := guard.tokenCap(); maxTokens > 0 {
		used := max(usage.Total(), guard.Used())
		room := maxTokens - used - guard.EstimateInput(input)
		if room < minAnswerOutput {
			text := listedAnswer("剩下的 token 额度不够让模型整理答复", records)
			if note := guard.raiseNote(); note != "" {
				text += "\n\n" + note
			}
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
		msg, _, err = readAssistantMessage(&adk.MessageVariant{IsStreaming: true, MessageStream: stream}, sink, usage, nil)
		if err != nil {
			usage.addBroken(ctx, "", input, nil, msg, false) // 断了也计费（failed_usage.go）；input 里已经有系统提示词
			// 写到一半，连写答复的时间也用完了：已经写出来的留着（timelimit.go），说明后面没写完
			if text := writtenAnswer(msg); text != "" && timeUp(ctx) {
				sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: timeUpNote}})
				return notice + text + timeUpNote, nil
			}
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
	if cutAtLimit(msg) {
		sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: truncatedNote}})
		msg.Content += truncatedNote
	}
	return notice + msg.Content, nil
}

// truncatedNote 接在被输出长度上限截断的答复后面。
const truncatedNote = "\n\n> 这份答复写到了模型一次能输出的长度上限，后面没有写完。"

// cutAtLimit 判断一次输出是不是写到长度上限被截断的。
func cutAtLimit(msg *schema.Message) bool {
	return msg != nil && msg.ResponseMeta != nil && isLengthFinish(msg.ResponseMeta.FinishReason)
}

// answerAfterSilence 在模型只思考、没写出正文时调用（思考型模型把输出长度用在了思考上时常见）：
// 本轮有查询结果就让模型只根据这些结果再写一次，这一次不带工具、提示它不用再长时间推理；还是写不出来就直接列出查到的结果。
// 一次都没查过就如实报错。
func (r *Runner) answerAfterSilence(ctx context.Context, chatModel model.BaseChatModel, instruction string,
	messages []*schema.Message, records []toolRecord, resultTokens int, finish string, sink event.Sink,
	result *TurnResult, guard *budgetGuard) (*TurnResult, error) {
	if len(records) == 0 {
		return result, &ExplainedError{Reason: "模型只思考、没有写出答复（" + finish + "）", Advice: "可以再问一次，或者换一个模型"}
	}
	const situation = "模型只思考、没有写出答复"
	notice := "> " + situation + "，下面是根据已经查到的结果另外整理的**阶段性答复**，可能不完整。需要的话可以接着追问。\n\n"
	answer, err := r.answerFromRecords(ctx, chatModel, instruction, messages, records, resultTokens, notice,
		"你刚才只思考、没有写出答复", sink, &result.Usage, guard)
	if err != nil {
		if ctx.Err() != nil && !timeUp(ctx) { // 有人点了停止
			return result, err
		}
		log.Printf("模型只思考、没有写出答复（%s），再整理一次也失败，改为直接列出查到的结果：%v", finish, err)
		answer = notice + listedAnswer(fmt.Sprintf("模型没能整理出答复（%s）", errorReason(err)), records)
		sink(event.Event{Type: event.TypeDraftReset, Data: struct{}{}})
		sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: answer}})
	}
	result.setPartial(answer)
	return result, nil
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
	messages []*schema.Message, records []toolRecord, resultTokens int, reason, partial string, cause error, sink event.Sink,
	result *TurnResult, guard *budgetGuard) (*TurnResult, error) {
	if len(records) > 0 {
		notice := fmt.Sprintf("> 模型输出多次中断（%s），下面是根据已经查到的结果给出的**阶段性答复**，可能不完整。"+
			"需要的话可以接着追问。\n\n", reason)
		answer, err := r.answerFromRecords(ctx, chatModel, instruction, messages, records, resultTokens, notice,
			"模型输出多次中断（"+reason+"）", sink, &result.Usage, guard)
		if err == nil {
			result.setPartial(answer)
			return result, &ExplainedError{Reason: "模型输出多次中断，已根据查到的结果给出阶段性答复", Cause: cause}
		}
		log.Printf("模型输出中断后整理阶段性答复也失败：%v", err)
	}
	result.Answer = brokenAnswer(partial, cause)
	return result, cause
}

// listedMarker 写在程序列出的答复开头，IsListedAnswer 据此认出来。
const listedMarker = "未经模型分析"

// IsListedAnswer 判断答复是不是程序直接列出的结果（listedAnswer）：每条结果都带编号，
// 算不上“答复引用了”，学工具习惯时不算（chat/toolhabits.go）。
func IsListedAnswer(answer string) bool {
	return strings.Contains(answer, "（"+listedMarker+"，")
}

// listedSummaryRunes 是程序列结果时每条摘要最多多少字：详细数字点证据编号看来源，这里只要一眼看懂查了什么、大概什么结果。
const listedSummaryRunes = 160

// listedAnswer 是模型整理不了答复时（剩下的 token 不够，或者模型报错、没写出正文），程序直接写的答复：
// 列出本轮每次查询的证据编号和摘要。不调用模型，所以不花 token；事实和编号都来自工具结果本身。
// why 是开头说明“为什么是程序列的”，例如“剩下的 token 额度不够让模型整理答复”。
//
// 每条写成“查了什么（工具）：要点”：模型给这次查询起的标题（例如“当前最近5分钟规则组漏评次数”）放在前面，
// 摘要压成一行、最多 listedSummaryRunes 字。早先的版本直接列工具结果的原文摘要，标签和 YAML 一长串，很难读。
func listedAnswer(why string, records []toolRecord) string {
	var b strings.Builder
	b.WriteString(why + "，下面直接列出本轮已经查到的结果（" + listedMarker + "，点证据编号看详细数字）：\n\n")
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
// hold 不为空时文字先不推（hold.go），每写一段告诉它一声，由调用方确定是最终答复以后再推；中途出错时把攒着的推出去
// （和不攒时一样：接着问之前清掉、或者保留已经写出的文字）。
//
// 思考型模型的输出先是思考过程（不显示），再是答复或工具调用。思考结束时推送 thinking_done 并把时长记进
// spent.Thinking：从开始读这次输出算起，到出第一个字、开始写工具调用，或者输出结束、中断为止。
// 从开始读算起而不是从第一段思考算起，是为了和页面上“模型正在思考 N 秒”的计时一致（那个从开始等模型算起）。
func readAssistantMessage(output *adk.MessageVariant, sink event.Sink, spent *Usage, hold func(string)) (*schema.Message, bool, error) {
	if !output.IsStreaming {
		msg := output.Message
		if msg == nil {
			return nil, false, errors.New("模型返回了空消息")
		}
		if len(msg.ToolCalls) == 0 && msg.Content != "" && hold == nil {
			sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: msg.Content}})
			return msg, true, nil
		}
		return msg, false, nil
	}

	stream := output.MessageStream
	defer stream.Close()

	var chunks []*schema.Message
	streamed := false
	var held strings.Builder // hold 时攒着的文字
	calling := false         // 已经开始写工具调用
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
			if held.Len() > 0 && !calling {
				sink(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: held.String()}})
				streamed = true
			}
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
		if len(chunk.ToolCalls) > 0 {
			calling = true
		}
		switch {
		case chunk.Content == "":
		case hold != nil:
			held.WriteString(chunk.Content)
			hold(chunk.Content)
		default:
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
