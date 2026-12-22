package agent

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"

	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// 本文件把多 Agent（team.go）和人机协作（desk.go：插话、询问卡片、计划）接进一轮回答：
// 决定这一轮有没有派活工具、主管多拿哪些工具、提示词多哪一节、多套哪些中间件。
//
// “允许派子 Agent”开关关掉（TeamOptions.Enabled 为 false）时，这里什么都不加：提示词、工具和 rc.17 一模一样，
// 只多一样——有人看着的网页回答里人可以插话（插话的说明写在接进去的那段话里，不改提示词）。

// collabSetup 是这一轮多出来的东西。
type collabSetup struct {
	team     *team
	desk     *desk
	cache    *queryCache     // 共用查询缓存（多 Agent 或续查时才有）
	tools    []tool.BaseTool // 加给主管的协作工具
	prompt   string          // 加在主管系统提示词后面的一节
	handlers []adk.ChatModelAgentMiddleware
	review   *reviewDesk // 复核员（review.go）；复核开关关着时为 nil
}

// minTeamCap 是一直生效的 token 上限至少要多大，才真的派得出一个子 Agent：主管第一次调用（提示词、工具说明加思考）
// 大约用掉一份 minAgentTokens，剩下的一半还要够一个子 Agent 起步（budgetGuard.reserve 的规则）。
//
// 它不是“上限小就少派”：派不派、派几个由主管按问题定，不看上限。比它小时派活一定会被拒，
// 还给派活工具的话，主管会白白用掉一次调用去派，3 万的上限就一条也查不成了（一次调用光输入就要 1 万多）。
const minTeamCap = 3 * minAgentTokens

// teamOffReason 返回这一轮为什么一个子 Agent 都派不出去（空表示派得出去）：从头到尾没人看着、token 上限又小于 minTeamCap。
// 有人看着的网页回答、没设 token 上限的、子 Agent 用本地模型的（不占额度）都派得出去。
func teamOffReason(limits Limits, tokenCap int, sub ModelChoice) string {
	if limits.Unattended != nil || tokenCap <= 0 || tokenCap >= minTeamCap || sub.Local {
		return ""
	}
	return fmt.Sprintf("token 上限 %s 只够主管自己查；上限调到 %s 以上或者留空（不限），就能派子 Agent 分头查",
		formatTokenCount(tokenCap), formatTokenCount(minTeamCap))
}

// formatTokenCount 把 token 数写成“3 万”“15 万”“8000”这样好读的样子。
func formatTokenCount(n int) string {
	if n >= 10000 && n%10000 == 0 {
		return fmt.Sprintf("%d 万", n/10000)
	}
	if n >= 10000 {
		return fmt.Sprintf("%.1f 万", float64(n)/10000)
	}
	return fmt.Sprint(n)
}

// setupCollab 准备这一轮的多 Agent 和人机协作。guard 是主管的额度（nil 表示不限 token），sink 推事件给页面。
func (r *Runner) setupCollab(ctx context.Context, in TurnInput, choice ModelChoice, guard *budgetGuard, tokenCap int,
	sink event.Sink) *collabSetup {
	c := &collabSetup{}
	sub, subIsQuery := in.QueryModel, true // 子 Agent 用查询模型，没设时和主管用同一个
	if sub.Model == nil {
		sub, subIsQuery = choice, false
	}
	teamOn := in.Team.Enabled && in.Tools != nil
	if teamOn {
		if reason := teamOffReason(in.Limits, tokenCap, sub); reason != "" {
			teamOn = false
			emit(sink, event.Activity{ID: "team-off", Type: "agent.off", Direction: event.DirectionOut,
				Title: "这次没派子 Agent", Status: reason, Pos: event.PosStart})
			in.Trace.Add(TraceNode{Kind: TraceNote, Agent: MainAgent, Text: reason})
		}
	}
	if teamOn || in.Resume != nil {
		c.cache = newQueryCache()
	}
	if teamOn {
		c.team = newTeam(ctx, r, sub, in.Tools.Tools, in.Tools.Label, guard, c.cache, in.Recorder, in.Trace, sink)
		c.team.subIsQuery = subIsQuery
		c.team.maxRunning = in.Team.maxRunning()
		c.team.watched = in.Team.Watched
		c.team.toolBudget = in.ToolResultTokens
		c.team.subPrompt = func(sa *subAgent) string { return subAgentInstruction(in, sa) }
		c.team.clock = func() string { return clockNote(in.Env, time.Now()) }
		if in.Tools.CatalogActive() {
			c.team.selector = func() *toolSelector { return newToolSelector(in.Tools) }
		}
	}
	c.desk = newDesk(c.team, in.Live, in.Trace, sink)
	c.desk.planning = in.Team.Enabled
	if in.Team.Enabled {
		c.tools = supervisorTools(c.team, c.desk)
		prior, pinned, restartNow := "", false, ""
		if c.team != nil && len(in.Team.PriorAgents) > 0 {
			c.tools = append(c.tools, &restartAgentTool{tm: c.team, prior: in.Team.PriorAgents})
			prior = formatPriorAgents(in.Team.PriorAgents)
			pinned = slices.ContainsFunc(in.Team.PriorAgents, func(p PriorAgent) bool { return p.Pinned })
		}
		// 用户点进一个已解决的子 Agent 直接对它说了话：一开始就按上次的进度重启它，主管等它的新报告
		if rn := in.Team.RestartNow; rn != nil && c.team != nil {
			if sa, err := c.team.restartPrior(in.Team.PriorAgents, rn.Ref, rn.Text, firstNonEmptyText(rn.By, "用户")); err != nil {
				restartNow = fmt.Sprintf("用户想对之前的子 Agent %s 说：“%s”，但没能重启它（%s）。按用户的话自己接着查。", rn.Ref, rn.Text, err)
			} else {
				restartNow = fmt.Sprintf("用户点进之前的子 Agent %s「%s」直接对它说：“%s”。它已经按上次的进度重启（现在是 %s），在后台查；"+
					"用 wait_agents 收它的新报告，再结合之前的答复给一份更新后的答复。", rn.Ref, sa.title, rn.Text, sa.id)
			}
		}
		// 复核开关开着：主管写答复前把结论要点交复核员（review.go）
		if in.Team.Review {
			c.review = newReviewDesk(in, choice, guard, c.team, c.desk, sink)
			c.tools = append(c.tools, &reviewFindingsTool{desk: c.review})
			c.handlers = append(c.handlers, &reviewNudge{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}, desk: c.review})
		}
		maxRunning := in.Team.maxRunning()
		c.prompt = prompts.Render("agent/team.tmpl", map[string]any{
			"Dispatch": c.team != nil, "Ask": in.Live != nil, "MaxRunning": maxRunning, "MaxRounds": maxDispatchRounds,
			"Watched":  in.Team.Watched != nil,
			"MaxCards": maxCardsPerTurn, "Prior": prior, "Pinned": pinned, "RestartNow": restartNow,
			"Review": c.review != nil, "ReviewMinSteps": reviewMinSteps, "MaxReviews": maxReviews,
		})
	}
	if in.Live != nil || c.team != nil {
		c.handlers = append(c.handlers, &supervisorInjector{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}, desk: c.desk})
	}
	return c
}

// subAgentInstruction 是子 Agent 的系统提示词：先是和主管一样的环境说明、资源和工作规则（只读、标来源这些规矩对谁都一样），
// 后面接它是谁、只做哪件活、怎么交报告、怎么发消息（prompts/agent/sub-agent.tmpl）。
// 不带会话记忆、附件清单和技能：主管派活时会把相关的写进派活内容。
func subAgentInstruction(in TurnInput, sa *subAgent) string {
	head := prompts.Render("agent/sub-agent.tmpl", map[string]any{
		"ID": sa.id, "Title": sa.title, "MaxSteps": subAgentMaxIterations, "MaxMessages": maxAgentMessages,
		"Watched":      in.Team.Watched != nil,
		"MessageRunes": agentMessageRunes, "Tools": strings.Join(sa.toolNames, "、"),
	})
	// 共用的环境说明和工作规则放前面、每个子 Agent 自己的放后面：几个子 Agent（和主管）的提示词开头一字不差，
	// 模型厂商按开头相同的部分缓存，后派的子 Agent 和同一会话后面的问题能直接用上
	return buildInstruction(in.Project, in.Env, in.Scope, in.Tools, in.Language, time.Now()) + "\n\n" + head
}

// collabLabels 是协作工具在运行记录里的中文名。
var collabLabels = map[string]string{
	NameDispatchAgent: "派活", NameWaitAgents: "等报告和消息", NameMessageAgent: "发消息", NameStopAgent: "停掉子 Agent",
	NameAskUser: "询问卡片", NameUpdatePlan: "列计划", NameSendMessage: "发消息", NameWaitReply: "等回复",
	NameReviewFindings: "交复核员查要点",
}
