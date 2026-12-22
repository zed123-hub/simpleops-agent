package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// 本文件是一个子 Agent 怎么跑：自己的上下文（系统提示词 + 派活内容）、主管指定的一部分只读工具、查询模型，
// 没人看着时最多 subAgentMaxIterations 轮（有人看着不限，team_steps.go），最后交一份短报告。
// 过程（每次模型调用的思考、每次工具调用）记进运行记录，右侧“协作”面板据此显示；主管只看报告和消息，不看过程原文（省主管的上下文就省在这里）。

// runAgent 跑一个子 Agent，直到交报告、出错、被停掉或这一轮结束。在自己的 goroutine 里调用。
func (tm *team) runAgent(ctx context.Context, sa *subAgent) {
	defer tm.afterAgent(sa)
	defer func() {
		if r := recover(); r != nil { // 子 Agent 里哪里出了程序错误只算它没查成，不能让整轮回答失败
			log.Printf("子 Agent %s 程序出错（panic）：%v", sa.id, r)
			tm.finishAgent(sa, agentError, "", "SimpleOps 内部出错，这个子 Agent 没查完")
		}
	}()
	status, report, errText := tm.runAgentLoop(ctx, sa)
	if ctx.Err() != nil && status != agentDone {
		if errors.Is(context.Cause(ctx), errAgentStopped) {
			return // 被主管停掉：stop 已经记过了
		}
		status, report, errText = agentStopped, "", turnStopReason(ctx) // 整轮停了，不是它自己出错
	}
	tm.finishAgent(sa, status, report, errText)
}

// turnEnded 是整轮停下来、子 Agent 跟着停时 context 的原因，reason 写进它的面板。
type turnEnded struct{ reason string }

// Error 带上 context canceled：HTTP 客户端把取消的原因写进查询的错误里，对话服务靠这几个字认出是被取消的（chat.markCanceled）。
func (e *turnEnded) Error() string { return e.reason + "（" + context.Canceled.Error() + "）" }

// ErrStoppedByUser 是有人点了停止时取消回答用的原因（对话服务取消时传进来）。
var ErrStoppedByUser = fmt.Errorf("已手动停止（%w）", context.Canceled)

// turnStopReason 说明一轮回答（或者里面的子 Agent）为什么停了。ctx 已经取消。
func turnStopReason(ctx context.Context) string {
	cause := context.Cause(ctx)
	var ended *turnEnded
	switch {
	case errors.As(cause, &ended):
		return ended.reason
	case errors.Is(cause, ErrStoppedByUser):
		return "有人点了停止，整轮回答停了"
	case errors.Is(cause, context.DeadlineExceeded):
		return "到了时长上限，整轮回答停了"
	}
	return "SimpleOps 正在停止或重启，整轮回答停了"
}

// turnEndReason 是一轮回答结束（result、err 是它的结果）时，还没查完的子 Agent 为什么停。
func turnEndReason(ctx context.Context, err error) string {
	switch {
	case ctx.Err() != nil:
		return turnStopReason(ctx)
	case err != nil:
		return "主管 Agent 出错，整轮回答停了：" + explain(err).Error()
	}
	return "主管已经写完答复，不再等它"
}

// subAgentTools 是派给子 Agent 的工具：主管指定的查询工具（套上共用缓存和它自己的重复检测）+ 发消息、等回复。
func (tm *team) subAgentTools(ctx context.Context, sa *subAgent) []tool.BaseTool {
	allowed := map[string]bool{}
	for _, n := range sa.toolNames {
		allowed[n] = true
	}
	var picked []tool.BaseTool
	for _, bt := range tm.tools {
		if info, err := bt.Info(ctx); err == nil && info != nil && allowed[info.Name] && !subAgentWithheld(info.Name) {
			picked = append(picked, bt)
		}
	}
	picked = withCache(ctx, picked, tm.cache, func(ctx context.Context, name, args, note string) {
		tm.trace.Add(TraceNode{Kind: TraceNote, Agent: sa.id, Parent: sa.traceID, Tool: name, Arguments: args, Text: note})
	})
	picked = guardRepeats(ctx, picked)
	return append(picked, &sendMessageTool{tm: tm, from: sa}, &waitReplyTool{tm: tm, sa: sa})
}

// unknownToolResult 是子 Agent 调了没派给它的工具时给它看的结果（不报错，免得整个子 Agent 中断）。
func unknownToolResult(_ context.Context, name, _ string) (string, error) {
	return jsonText(tools.Output{EvidenceIDs: []string{}, Status: string(evidence.StatusDenied),
		Summary: fmt.Sprintf("没有派给你 %s 这个工具：只用派活内容里列出的工具；需要别的数据时用 send_message 告诉主管", name)}), nil
}

// runAgentLoop 是子 Agent 的“想 → 调工具 → 再想”循环。返回状态、报告和出错原因。
func (tm *team) runAgentLoop(ctx context.Context, sa *subAgent) (status, report, errText string) {
	truncated := false // 最后一次输出被长度上限截断、又没有调用工具
	// 子 Agent 自己的额度：领到多少用多少（主管上限生效时才生效，和主管一样）；不限 token 时只受轮数限制
	// 整轮有 token 上限、子 Agent 用的不是本地模型时一定套额度检查，领到 0 也套（额度 0 就是一次都不能调，不是不限）；
	// 每一次调用都要放得下（perCall），包括第一次
	var chatModel = tm.model.Model
	if tm.guard != nil && tm.guard.max > 0 && !tm.model.Local {
		guard := &budgetGuard{max: sa.reserved, perCall: true, active: tm.guard.active}
		chatModel = &budgetModel{inner: chatModel, guard: guard}
	}
	// 步数：网页回答有人看着时不限，页面关掉以后按 subAgentMaxIterations 拦（team_steps.go）；
	// 从头到尾没人看着的（任务、故障自动调查）照旧交给 Eino 的 MaxIterations
	maxIterations := subAgentMaxIterations
	if tm.watched != nil {
		maxIterations = unlimitedIterations
		chatModel = newStepCapModel(chatModel, subAgentMaxIterations, tm.capped)
	}
	handlers := []adk.ChatModelAgentMiddleware{newArgsFixer()}
	if c := newToolResultCompactor(tm.model.BudgetFor(tm.toolBudget, toolResultShare), nil); c != nil {
		handlers = append(handlers, c)
	}
	if tm.selector != nil {
		if s := tm.selector(); s != nil {
			handlers = append(handlers, s)
		}
	}
	tap := newStateTap() // 记下每次调用模型的输入：输出读到一半被停掉时，用来估这一次用了多少 token
	handlers = append(handlers, &agentInboxInjector{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}, tm: tm, sa: sa}, tap)
	agentTools := tm.subAgentTools(ctx, sa)
	instruction := tm.subPrompt(sa)
	prompt := promptVersion(instruction)
	agent, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
		Name:        "simpleops_sub_agent",
		Description: prompts.Text("agent/description.md"),
		Instruction: instruction,
		Model:       chatModel,
		ToolsConfig: adk.ToolsConfig{ToolsNodeConfig: compose.ToolsNodeConfig{Tools: agentTools,
			UnknownToolsHandler: unknownToolResult, ToolCallMiddlewares: []compose.ToolMiddleware{toolFailures()}}},
		GenModelInput: plainModelInput,
		MaxIterations: maxIterations,
		Handlers:      handlers,
	})
	if err != nil {
		return agentError, "", "创建子 Agent 失败：" + err.Error()
	}
	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: agent, EnableStreaming: tm.runner.streaming})
	events := runner.Run(ctx, []*schema.Message{schema.UserMessage(sa.brief + tm.clockLine())})

	existing := toolNames(ctx, agentTools)
	nodes := map[string]string{} // 工具调用 ID → 运行记录节点
	args := map[string]string{}  // 工具调用 ID → 原样的参数（存进度时要和下一轮的查询逐字对上）
	callStart := tm.trace.Elapsed()
	quiet := func(event.Event) {} // 子 Agent 的文字不进主对话，只进运行记录
	for {
		ev, ok := events.Next()
		if !ok {
			break
		}
		if ev.Err != nil {
			if errors.Is(ev.Err, adk.ErrExceedMaxIterations) || errors.Is(ev.Err, errTokenBudget) || errors.Is(ev.Err, errCallBudget) {
				why := fmt.Sprintf("到了子 Agent 的上限（最多 %d 轮", subAgentMaxIterations)
				if tm.watched != nil { // 网页回答只有页面关掉以后才会到这里
					why = fmt.Sprintf("页面已经关掉，到了没人看着时子 Agent 的上限（最多 %d 轮", subAgentMaxIterations)
				}
				if sa.reserved > 0 {
					why += fmt.Sprintf("、%d tokens", sa.reserved)
				}
				return agentDone, tm.limitReport(sa, why+"）"), ""
			}
			if ctx.Err() != nil {
				return agentStopped, "", ""
			}
			return agentError, tm.limitReport(sa, "出错了"), explain(ev.Err).Error()
		}
		if ev.Output == nil || ev.Output.MessageOutput == nil {
			continue
		}
		output := ev.Output.MessageOutput
		switch output.Role {
		case schema.Assistant:
			var spent Usage
			msg, _, err := readAssistantMessage(output, quiet, &spent, nil)
			if err != nil {
				if output.IsStreaming { // 被停掉、到点掐断、网络断开：厂商照样计费（failed_usage.go）
					spent.addBroken(ctx, instruction, tap.input(), agentTools, msg, tm.queryIsSub())
					tm.mu.Lock()
					sa.usage.merge(spent)
					tm.mu.Unlock()
				}
				if ctx.Err() != nil {
					return agentStopped, "", ""
				}
				return agentError, tm.limitReport(sa, "模型输出中断"), explain(err).Error()
			}
			markQueryIf(msg, tm.queryIsSub()) // 先打标记再记用量：用查询模型时记到它名下
			spent.Add(msg)
			tm.mu.Lock()
			sa.usage.merge(spent)
			if len(msg.ToolCalls) > 0 {
				sa.steps++
			}
			tm.mu.Unlock()
			in, out := usageOf(msg)
			now := tm.trace.Elapsed()
			tm.trace.Add(TraceNode{Kind: TraceModel, Agent: sa.id, Parent: sa.traceID, Model: tm.model.Name, PromptVersion: prompt,
				InputTokens: in, OutputTokens: out, CachedTokens: cachedOf(msg), StartMS: callStart, DurationMS: now - callStart,
				Reasoning: msg.ReasoningContent, Text: msg.Content})
			tm.trace.Update(sa.traceID, func(n *TraceNode) {
				n.Steps = sa.steps
				n.Tokens += in + out
			})
			if len(msg.ToolCalls) == 0 {
				report = msg.Content
				// 写到输出长度上限（每次最多 subAgentStepCap）被截断的半截文字不当报告用，由程序按查到的结果列
				truncated = msg.ResponseMeta != nil && isLengthFinish(msg.ResponseMeta.FinishReason)
				continue
			}
			for _, call := range msg.ToolCalls {
				args[call.ID] = call.Function.Arguments
				nodes[call.ID] = tm.trace.Add(TraceNode{Kind: TraceTool, Agent: sa.id, Parent: sa.traceID,
					Tool: call.Function.Name, CallID: call.ID, Title: tm.label(call.Function.Name), Arguments: call.Function.Arguments,
					Status: "running"})
				if !existing[call.Function.Name] { // 没有派给它的工具：Eino 不推结果，直接标成没有执行（tool_errors.go）
					out := missingTool(call.Function.Name)
					tm.trace.Update(nodes[call.ID], func(n *TraceNode) { n.Status, n.Text = out.Status, out.Summary })
				}
			}
		case schema.Tool:
			msg, err := output.GetMessage()
			if err != nil {
				return agentError, tm.limitReport(sa, "读取工具结果失败"), err.Error()
			}
			var out tools.Output
			_ = json.Unmarshal([]byte(msg.Content), &out)
			id := nodes[msg.ToolCallID]
			tm.trace.Update(id, func(n *TraceNode) {
				n.Status, n.Text, n.Evidence, n.ResultChars = out.Status, out.Summary, out.EvidenceIDs, len([]rune(msg.Content))
				n.DurationMS = tm.trace.Elapsed() - n.StartMS
			})
			if !isTeamTool(output.ToolName) {
				tm.mu.Lock()
				sa.records = append(sa.records, toolRecord{tool: output.ToolName,
					label:     tm.label(output.ToolName) + "（子 Agent「" + sa.title + "」）",
					arguments: args[msg.ToolCallID], content: msg.Content})
				tm.mu.Unlock()
			}
			callStart = tm.trace.Elapsed()
		}
	}
	report = strings.TrimSpace(report)
	if truncated {
		return agentDone, tm.limitReport(sa, "报告写到一半到了输出长度上限"), ""
	}
	if report == "" {
		return agentDone, tm.limitReport(sa, "子 Agent 没有写报告"), ""
	}
	return agentDone, tm.cleanText(sa.id, report, agentReportRunes), ""
}

// queryIsSub 判断子 Agent 用的是不是查询模型（用量记到查询模型名下）。
func (tm *team) queryIsSub() bool { return tm.subIsQuery }

// isTeamTool 判断是不是团队协作用的工具（派活、发消息、等回复……）：它们不查东西、不留证据，不算“查到的结果”。
func isTeamTool(name string) bool { return teamToolNames[name] }

// subAgentWithheld 报告这个工具是不是不派给子 Agent：协作工具（派活、问人、重启……只有主管有），
// 和个人记忆的工具（记一笔、查记忆）。个人记忆只记用户本人说的话（docs/design/32），子 Agent 看到的都是工具结果，
// 让它记一笔等于把日志、网页里的话写进用户的记忆；查记忆也只有主管需要（它面对用户、负责答复）。
func subAgentWithheld(name string) bool {
	return teamToolNames[name] || name == tools.NameNoteMemory || name == tools.NameSearchMemory
}

// markQueryIf 在 query 为 true 时给消息打上“查询模型”的标记（用量统计按两个模型分开记，见 Usage.Add）。
func markQueryIf(msg *schema.Message, query bool) {
	if query {
		markQuery(msg)
	}
}

// usageOf 取出一次模型输出报告的输入、输出 token（没有报告时为 0）。
func usageOf(msg *schema.Message) (int, int) {
	if msg == nil || msg.ResponseMeta == nil || msg.ResponseMeta.Usage == nil {
		return 0, 0
	}
	u := msg.ResponseMeta.Usage
	if u.PromptTokens == 0 && u.CompletionTokens == 0 {
		return u.TotalTokens, 0
	}
	return u.PromptTokens, u.CompletionTokens
}

// limitReport 是子 Agent 没能自己写报告时（到上限、出错、没写），程序替它列出已经查到的结果，不再调用模型。
func (tm *team) limitReport(sa *subAgent, why string) string {
	tm.mu.Lock()
	records := append([]toolRecord(nil), sa.records...)
	tm.mu.Unlock()
	return listedAnswer(why+"，没有写完报告", records)
}

// citeMark 匹配 [E编号]。
var citeMark = regexp.MustCompile(`\[(E\d+)\]`)

// cleanText 核对子 Agent 报告、消息里的证据编号：本轮没有的编号（编出来的）删掉，并在运行记录里记一笔；再截到 limit 个字。
func (tm *team) cleanText(agentID, text string, limit int) string {
	if tm.recorder == nil { // 没有证据登记（只在测试里）：不核对编号
		return truncateRunes(strings.TrimSpace(text), limit)
	}
	items := tm.recorder.All()
	known := map[string]bool{}
	for _, item := range items {
		known[item.ID] = true
	}
	text = evidence.NormalizeCitations(text, items) // [E1、E2] 先拆成 [E1][E2]，不然合写的编号核对不到
	var fake []string
	text = citeMark.ReplaceAllStringFunc(text, func(m string) string {
		id := m[1 : len(m)-1]
		if known[id] {
			return m
		}
		fake = append(fake, id)
		return ""
	})
	if len(fake) > 0 {
		tm.trace.Add(TraceNode{Kind: TraceNote, Agent: agentID, Text: fmt.Sprintf("引用了本轮不存在的证据编号 %s，已删掉", strings.Join(fake, "、"))})
	}
	return truncateRunes(strings.TrimSpace(text), limit)
}
