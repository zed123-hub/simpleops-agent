package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
	"github.com/eino-contrib/jsonschema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// 本文件是多 Agent 和人机协作用的工具。它们不查被管环境、不留证据，只在 SimpleOps 自己里面动：
//
//	主管：dispatch_agent 派活、wait_agents 等报告和消息、message_agent 发消息、stop_agent 停掉、
//	      ask_user 发询问卡片（只有主管能问人，没人看着时不提供）、update_plan 列计划、
//	      review_findings 写答复前把结论要点交复核员（review.go）
//	子 Agent：send_message 发消息、wait_reply 等一小会儿回复
//
// 工具说明的文字在 prompts/tools/<工具名>.md。这些工具的调用不显示成“工作步骤”，而是对话里的小字提示。

// 工具名。
const (
	NameDispatchAgent  = "dispatch_agent"
	NameWaitAgents     = "wait_agents"
	NameMessageAgent   = "message_agent"
	NameStopAgent      = "stop_agent"
	NameAskUser        = "ask_user"
	NameUpdatePlan     = "update_plan"
	NameSendMessage    = "send_message"
	NameWaitReply      = "wait_reply"
	NameRestartAgent   = "restart_agent"
	NameReviewFindings = "review_findings"
)

// teamToolNames 是上面这些工具：页面上不显示成步骤，阶段性答复里不算“查到的结果”。
var teamToolNames = map[string]bool{
	NameDispatchAgent: true, NameWaitAgents: true, NameMessageAgent: true, NameStopAgent: true,
	NameAskUser: true, NameUpdatePlan: true, NameSendMessage: true, NameWaitReply: true, NameRestartAgent: true,
	NameReviewFindings: true,
}

// IsCollabTool 判断是不是协作用的工具（对话服务保存步骤、学工具习惯时跳过）。
func IsCollabTool(name string) bool { return teamToolNames[name] }

// toolInfo 按 prompts/tools/<name>.md 和参数格式生成工具说明。
func toolInfo(name string, properties map[string]any, required []string) *schema.ToolInfo {
	text := prompts.Tool(name, nil)
	props := map[string]any{}
	for key, p := range properties {
		m, _ := p.(map[string]any)
		copied := map[string]any{}
		for k, v := range m {
			copied[k] = v
		}
		if d := text.Param(key); d != "" {
			copied["description"] = d
		}
		props[key] = copied
	}
	raw := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		raw["required"] = required
	}
	data, _ := json.Marshal(raw)
	var s jsonschema.Schema
	if err := json.Unmarshal(data, &s); err != nil {
		s = jsonschema.Schema{Type: "object"}
	}
	return &schema.ToolInfo{Name: name, Desc: text.Desc, ParamsOneOf: schema.NewParamsOneOfByJSONSchema(&s)}
}

var (
	stringParam      = map[string]any{"type": "string"}
	integerParam     = map[string]any{"type": "integer"}
	stringArrayParam = map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
)

// collabResult 是协作工具统一的返回格式：和查询工具一样带 status、summary，没有证据编号。
func collabResult(status evidence.Status, summary string, data any) string {
	return jsonText(tools.Output{EvidenceIDs: []string{}, Status: string(status), Summary: summary, Data: data})
}

func collabError(err error) (string, error) {
	return collabResult(evidence.StatusError, err.Error(), nil), nil
}

// —— 主管的工具 ——

type dispatchTool struct{ tm *team }

func (t *dispatchTool) Info(context.Context) (*schema.ToolInfo, error) {
	return toolInfo(NameDispatchAgent, map[string]any{
		"title": stringParam, "goal": stringParam, "deliverable": stringParam,
		"tools": stringArrayParam, "avoid": stringParam, "context": stringParam,
	}, []string{"title", "goal"}), nil
}

func (t *dispatchTool) InvokableRun(_ context.Context, args string, _ ...tool.Option) (string, error) {
	var req dispatchRequest
	if err := json.Unmarshal([]byte(args), &req); err != nil {
		var loose struct {
			dispatchRequest
			Tools string `json:"tools"`
		}
		if json.Unmarshal([]byte(args), &loose) != nil {
			return collabError(errors.New("参数格式不对：要写 title、goal，tools 是工具名的数组"))
		}
		req = loose.dispatchRequest
		req.Tools = splitList(loose.Tools)
	}
	sa, err := t.tm.dispatch(req)
	if err != nil {
		return collabError(err)
	}
	return collabResult(evidence.StatusOK, fmt.Sprintf("已派出 %s「%s」，它在后台查；用 wait_agents 收报告和消息", sa.id, sa.title),
		map[string]any{"agent": sa.id, "title": sa.title, "tools": sa.toolNames}), nil
}

// splitList 把“a, b、c”这样写在一个字符串里的列表拆开（模型偶尔这样写数组参数）。
func splitList(s string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '、' || r == '，' || r == ' ' }) {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

type waitAgentsTool struct{ desk *desk }

func (t *waitAgentsTool) Info(context.Context) (*schema.ToolInfo, error) {
	return toolInfo(NameWaitAgents, map[string]any{"seconds": integerParam}, nil), nil
}

func (t *waitAgentsTool) InvokableRun(ctx context.Context, args string, _ ...tool.Option) (string, error) {
	var in struct {
		Seconds int `json:"seconds"`
	}
	_ = json.Unmarshal([]byte(args), &in)
	limit := defaultAgentWait
	if in.Seconds > 0 {
		limit = min(time.Duration(in.Seconds)*time.Second, maxAgentWait)
	}
	text, err := t.desk.wait(ctx, limit)
	switch {
	case errors.Is(err, errNothingToWait):
		return collabResult(evidence.StatusEmpty, "没有在跑的子 Agent，也没有等回答的卡片，不用等", nil), nil
	case errors.Is(err, errCardTimeout):
		return "", err // 卡片等了太久没人答：整轮按已有结果收尾（Runner 列出查到的结果，不再调用模型）
	case err != nil:
		return "", err
	case text == "":
		return collabResult(evidence.StatusEmpty, "等到时间了，还没有新的报告或消息", map[string]any{"agents": t.desk.agentSummary()}), nil
	case t.desk.team != nil && t.desk.team.running() > 0:
		// 提前叫醒（有事要拍板）或等到时间还没交齐：附上谁还在查
		return collabResult(evidence.StatusOK, "收到新的进展，见 data.updates；还有子 Agent 在查，见 data.agents",
			map[string]any{"updates": text, "agents": t.desk.agentSummary()}), nil
	case t.desk.team != nil && t.desk.team.dispatched() > 0:
		return collabResult(evidence.StatusOK, "子 Agent 都交完了，新的进展见 data.updates", map[string]any{"updates": text}), nil
	}
	return collabResult(evidence.StatusOK, "收到新的进展，见 data.updates", map[string]any{"updates": text}), nil
}

type messageAgentTool struct{ tm *team }

func (t *messageAgentTool) Info(context.Context) (*schema.ToolInfo, error) {
	return toolInfo(NameMessageAgent, map[string]any{"to": stringParam, "text": stringParam}, []string{"to", "text"}), nil
}

func (t *messageAgentTool) InvokableRun(_ context.Context, args string, _ ...tool.Option) (string, error) {
	var in struct{ To, Text string }
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return collabError(errors.New("参数格式不对：要写 to 和 text"))
	}
	if strings.EqualFold(strings.TrimSpace(in.To), MainAgent) {
		return collabError(errors.New("你就是主管，不用给自己发消息"))
	}
	summary, err := t.tm.deliver(MainAgent, in.To, in.Text)
	if err != nil {
		return collabError(err)
	}
	return collabResult(evidence.StatusOK, summary, nil), nil
}

type stopAgentTool struct{ tm *team }

func (t *stopAgentTool) Info(context.Context) (*schema.ToolInfo, error) {
	return toolInfo(NameStopAgent, map[string]any{"agent": stringParam, "reason": stringParam}, []string{"agent"}), nil
}

func (t *stopAgentTool) InvokableRun(_ context.Context, args string, _ ...tool.Option) (string, error) {
	var in struct{ Agent, Reason string }
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return collabError(errors.New("参数格式不对：要写 agent（子 Agent 编号，例如 A2）"))
	}
	sa, err := t.tm.stop(in.Agent, strings.TrimSpace(in.Reason))
	if err != nil {
		return collabError(err)
	}
	return collabResult(evidence.StatusOK, fmt.Sprintf("已停掉 %s「%s」", sa.id, sa.title), nil), nil
}

type askUserTool struct{ desk *desk }

func (t *askUserTool) Info(context.Context) (*schema.ToolInfo, error) {
	return toolInfo(NameAskUser, map[string]any{
		"question": stringParam, "options": stringArrayParam, "recommended": integerParam, "pauses": stringParam,
	}, []string{"question", "options"}), nil
}

func (t *askUserTool) InvokableRun(_ context.Context, args string, _ ...tool.Option) (string, error) {
	var in struct {
		Question    string   `json:"question"`
		Options     []string `json:"options"`
		Recommended int      `json:"recommended"`
		Pauses      string   `json:"pauses"`
	}
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return collabError(errors.New("参数格式不对：要写 question 和 options（2～4 个选项的数组）"))
	}
	card, err := t.desk.ask(in.Question, in.Options, in.Recommended, in.Pauses)
	if err != nil {
		return collabError(err)
	}
	return collabResult(evidence.StatusOK, fmt.Sprintf("卡片 %s 已发给用户。先接着做不依赖答案的事；需要答案才能往下时调用 wait_agents 等回答", card.ID),
		map[string]any{"card": card.ID}), nil
}

type updatePlanTool struct{ desk *desk }

func (t *updatePlanTool) Info(context.Context) (*schema.ToolInfo, error) {
	return toolInfo(NameUpdatePlan, map[string]any{
		"items": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{
			"text": map[string]any{"type": "string"}, "status": map[string]any{"type": "string", "enum": planStatuses},
		}, "required": []string{"text"}}},
	}, []string{"items"}), nil
}

func (t *updatePlanTool) InvokableRun(_ context.Context, args string, _ ...tool.Option) (string, error) {
	var in struct {
		Items []PlanItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(args), &in); err != nil || len(in.Items) == 0 {
		return collabError(errors.New("参数格式不对：items 是计划条目的数组，每条有 text 和 status"))
	}
	n := t.desk.updatePlan(in.Items)
	return collabResult(evidence.StatusOK, fmt.Sprintf("计划已更新（%d 条），页面上看得到", n), nil), nil
}

// —— 子 Agent 的工具 ——

type sendMessageTool struct {
	tm   *team
	from *subAgent
}

func (t *sendMessageTool) Info(context.Context) (*schema.ToolInfo, error) {
	return toolInfo(NameSendMessage, map[string]any{"to": stringParam, "text": stringParam}, []string{"to", "text"}), nil
}

func (t *sendMessageTool) InvokableRun(_ context.Context, args string, _ ...tool.Option) (string, error) {
	var in struct{ To, Text string }
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return collabError(errors.New("参数格式不对：要写 to（main、all 或子 Agent 编号）和 text"))
	}
	summary, err := t.tm.deliver(t.from.id, in.To, truncateRunes(in.Text, agentMessageRunes))
	if err != nil {
		return collabError(err)
	}
	return collabResult(evidence.StatusOK, summary+"。不用停下来等回复，接着干", nil), nil
}

type waitReplyTool struct {
	tm *team
	sa *subAgent
}

func (t *waitReplyTool) Info(context.Context) (*schema.ToolInfo, error) {
	return toolInfo(NameWaitReply, map[string]any{"from": stringParam, "seconds": integerParam}, nil), nil
}

func (t *waitReplyTool) InvokableRun(ctx context.Context, args string, _ ...tool.Option) (string, error) {
	var in struct {
		From    string `json:"from"`
		Seconds int    `json:"seconds"`
	}
	_ = json.Unmarshal([]byte(args), &in)
	d := 30 * time.Second
	if in.Seconds > 0 {
		d = time.Duration(in.Seconds) * time.Second
	}
	list := t.tm.waitReply(ctx, t.sa, in.From, d)
	if len(list) == 0 {
		return collabResult(evidence.StatusEmpty, "没等到回复：按已有的结果接着查，或者交报告并写明还缺什么", nil), nil
	}
	return collabResult(evidence.StatusOK, "收到消息，见 data.messages", map[string]any{"messages": formatMessages(list)}), nil
}

// teamTools 是主管手里的协作工具：有团队时有派活、等、发消息、停掉；有人看着时有询问卡片；列计划一直有。
func supervisorTools(tm *team, d *desk) []tool.BaseTool {
	var list []tool.BaseTool
	if tm != nil {
		list = append(list, &dispatchTool{tm: tm}, &waitAgentsTool{desk: d}, &messageAgentTool{tm: tm}, &stopAgentTool{tm: tm})
	} else if d.live != nil {
		list = append(list, &waitAgentsTool{desk: d}) // 没有子 Agent 也要能等卡片的回答
	}
	if d.live != nil {
		list = append(list, &askUserTool{desk: d})
	}
	if d.planning {
		list = append(list, &updatePlanTool{desk: d})
	}
	return list
}

// activityData 把卡片、计划写进小字提示的 Data。
func activityData(v any) json.RawMessage {
	data, _ := json.Marshal(v)
	return data
}

// emit 推一条小字提示。
func emit(sink event.Sink, a event.Activity) {
	if sink != nil {
		sink(event.Event{Type: event.TypeActivity, Data: a})
	}
}
