package tools

// 跨环境查询：在一个环境的会话里，查同一项目另一个环境的资源和知识库。
//
// 规矩是“看可以跨，改必须隔离”（docs/manual/zh/chat.md 的“查别的环境”）：
//   - 内置的只读工具（资源登记、Prometheus、只读命令、日志、知识库）多一个可选参数 environment，
//     不填就是当前环境；填了别的环境，就用那个环境登记的资源和凭据去查，证据上标着来自哪个环境；
//   - 那个环境设了“不允许别的环境来查”（Environment.Isolated）时拒绝；
//   - 没人看着的回答（任务、故障自动调查）只查自己的环境，除非任务明确打开了“允许查别的环境”（环境比对用）；
//   - 那个环境的工具开关照样算：在那边停用了的工具，从这边也查不了；
//   - 每次跨环境查询都记一条操作日志（谁、从哪个环境、查了哪个环境、用什么工具、查了什么）；
//   - MCP 工具按环境登记，名字里带着接入 ID，只查当前环境的，不跨环境；
//   - 写入（复盘草稿、开发资料）都只写会话所在的环境，和这里无关。

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/sensitive"
)

// CrossEnvQuery 是一次跨环境查询，记进操作日志。
type CrossEnvQuery struct {
	Actor          string // 谁问的（用户名；没人看着时是“任务”“自动调查”之类）
	ConversationID uint
	From           inventory.Scope // 会话所在的环境
	To             inventory.Scope // 查的环境
	Tool           string          // 工具名
	Query          string          // 查了什么（命令、PromQL、检索词……），已经打过码
	Status         string          // ok / empty / error / denied
}

// Auditor 记跨环境查询。服务启动时先建出来交给工具，操作日志准备好以后再填 Record（为空时只写日志）。
type Auditor struct {
	Record func(ctx context.Context, q CrossEnvQuery) error
}

func (a *Auditor) record(ctx context.Context, q CrossEnvQuery) {
	if a == nil || a.Record == nil {
		log.Printf("跨环境查询：%s 在 %s 查 %s（%s）", q.Actor, q.From, q.To, q.Tool)
		return
	}
	// 用独立的 context：回答被停止时，已经发生的查询也要记下来
	if err := a.Record(context.WithoutCancel(ctx), q); err != nil {
		log.Printf("警告：记跨环境查询的操作日志失败：%v", err)
	}
}

// environmentParam 是几个内置工具共用的参数说明。
const environmentParam = "可选。要查同一项目里别的环境时填那个环境的 ID（见系统提示里的“其他环境”），不填就是当前环境"

// at 返回在 env 环境里查询用的 runContext。env 为空或就是当前环境时返回自己。
// 不允许查那个环境时返回拒绝的原因（工具据此留一条“被拒绝”的证据）。
func (rc *runContext) at(ctx context.Context, env string) (*runContext, error) {
	env = strings.TrimSpace(env)
	if env == "" || env == rc.scope.Environment {
		return rc, nil
	}
	if rc.home.Environment != "" && env == rc.home.Environment {
		return rc.homeContext(), nil
	}
	target := inventory.Scope{ProjectID: rc.home.ProjectID, Environment: env}
	targetEnv, err := rc.deps.Inventory.Environment(target)
	if err != nil {
		return nil, fmt.Errorf("项目里没有环境 %q（可以查的环境见系统提示里的“其他环境”）", env)
	}
	if targetEnv.Isolated {
		return nil, fmt.Errorf("环境“%s”设置了不允许别的环境来查，要查请切换到那个环境再问", targetEnv.Name)
	}
	if rc.unattended && !rc.crossEnv {
		return nil, fmt.Errorf("没有人看着的任务和自动调查只查自己的环境（环境比对任务要在任务里打开“允许查别的环境”）")
	}
	location, err := rc.deps.Inventory.Location(target)
	if err != nil {
		location = time.UTC
	}
	switches := Switches(allEnabled{})
	if rc.switchesFor != nil {
		if switches, err = rc.switchesFor(ctx, target); err != nil {
			return nil, fmt.Errorf("读取环境“%s”的工具开关失败：%w", targetEnv.Name, err)
		}
	}
	next := *rc
	next.scope, next.location, next.switches = target, location, switches
	next.foreign = &foreignEnv{id: env, name: targetEnv.Name}
	return &next, nil
}

// homeContext 是回到会话所在环境的 runContext（从别的环境的 runContext 再切回来时用不到，留着保险）。
func (rc *runContext) homeContext() *runContext {
	next := *rc
	next.scope, next.foreign = rc.home, nil
	if loc, err := rc.deps.Inventory.Location(rc.home); err == nil {
		next.location = loc
	}
	return &next
}

// toolDisabledThere 报告这个工具在要查的那个环境里是不是停用了（当前环境停用的工具根本不会交给模型）。
func (rc *runContext) toolDisabledThere(name string) error {
	if rc.foreign == nil || !rc.switches.BuiltinDisabled(name) {
		return nil
	}
	return fmt.Errorf("环境“%s”在资源管理里停用了“%s”，从这边也查不了", rc.foreign.name, BuiltinLabel(name))
}

// enter 是每个支持 environment 参数的工具的第一步：换到要查的环境，并检查那边有没有停用这个工具。
// 不允许时留一条“被拒绝”的证据，返回的 Output 直接交给模型。
func (rc *runContext) enter(ctx context.Context, env, toolName string, item evidence.Evidence) (*runContext, *Output) {
	there, err := rc.at(ctx, env)
	if err == nil {
		err = there.toolDisabledThere(toolName)
	}
	if err != nil {
		item.Status, item.Error, item.Summary = evidence.StatusDenied, err.Error(), "没有查：不能查这个环境"
		item.Environment = strings.TrimSpace(env)
		if item.Target == "" {
			item.Target = inventory.Scope{ProjectID: rc.home.ProjectID, Environment: item.Environment}.String()
		}
		out := rc.record(item, nil)
		rc.audit(ctx, toolName, item.Query, item.Environment, string(evidence.StatusDenied))
		return nil, &out
	}
	return there, nil
}

// audit 记一次跨环境查询（只在查的不是会话所在环境时记）。
func (rc *runContext) audit(ctx context.Context, toolName, query, env, status string) {
	if env == "" || env == rc.home.Environment {
		return
	}
	masked, _ := sensitive.MaskSecrets(truncate(query, 500))
	rc.auditor.record(ctx, CrossEnvQuery{
		Actor: rc.actor, ConversationID: rc.conversationID,
		From: rc.home, To: inventory.Scope{ProjectID: rc.home.ProjectID, Environment: env},
		Tool: toolName, Query: masked, Status: status,
	})
}

// done 在跨环境查询结束时记操作日志（查当前环境时什么都不做）。
func (rc *runContext) done(ctx context.Context, toolName string, out Output, query string) Output {
	if rc.foreign != nil {
		rc.audit(ctx, toolName, query, rc.foreign.id, out.Status)
	}
	return out
}

// foreignEnv 是正在查的别的环境（证据上标着）。
type foreignEnv struct {
	id   string
	name string
}

// add 登记一条证据：查的是别的环境时在证据上标出来。工具都通过它（或 record）留证据。
func (rc *runContext) add(item evidence.Evidence) evidence.Evidence {
	if rc.foreign != nil && item.Environment == "" {
		item.Environment, item.EnvironmentName = rc.foreign.id, rc.foreign.name
	}
	return rc.recorder.Add(item)
}

// reachableEnvironments 返回这一轮能跨环境去查的别的环境（同一项目、没设“不允许别的环境来查”）。
// 没人看着又没打开“允许查别的环境”时为空。
func reachableEnvironments(inv *inventory.Inventory, turn Turn) []inventory.ScopeSummary {
	if turn.Unattended && !turn.CrossEnv {
		return nil
	}
	var out []inventory.ScopeSummary
	for _, s := range inv.Scopes() {
		if s.ProjectID == turn.Scope.ProjectID && s.Environment != turn.Scope.Environment && !s.Isolated {
			out = append(out, s)
		}
	}
	return out
}

// anyLogSources 报告当前环境或能跨过去查的环境里有没有登记日志来源（有才提供 query_logs）。
func anyLogSources(inv *inventory.Inventory, turn Turn) bool {
	if len(inv.LogSources(turn.Scope)) > 0 {
		return true
	}
	for _, s := range reachableEnvironments(inv, turn) {
		if len(inv.LogSources(s.Scope)) > 0 {
			return true
		}
	}
	return false
}

// foreignNote 在查的是别的环境时，往给模型的结果里加一句说明（format 里的 %s 是那个环境的名字）。
func (rc *runContext) foreignNote(data map[string]any, format string) map[string]any {
	if rc.foreign != nil {
		data["note"] = fmt.Sprintf(format, rc.foreign.name)
	}
	return data
}

// logsAuditQuery 是记进操作日志的日志查询条件（直接写了查询语句就记语句，否则记标签和关键字）。
func logsAuditQuery(in queryLogsInput) string {
	if strings.TrimSpace(in.Query) != "" {
		return in.Query
	}
	parts := make([]string, 0, len(in.Labels)+len(in.Contains))
	for k, v := range in.Labels {
		parts = append(parts, k+"="+v)
	}
	parts = append(parts, in.Contains...)
	return strings.Join(parts, " ")
}
