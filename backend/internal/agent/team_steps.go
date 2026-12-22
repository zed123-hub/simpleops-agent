package agent

import (
	"context"
	"sync"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// 子 Agent 的步数上限只在没人看着时生效（有人看着的会话，上限不该限制子 Agent 的能力）。
// Eino 的 MaxIterations 一直生效、中途改不了，所以网页回答里把它放开，改由 stepCapModel 在每次调用模型前数：
// 页面开着时只数不拦；页面关掉 1 分钟以后（team.capped），已经调用满 subAgentMaxIterations 次的不再调用，
// 和 Eino 到上限一样由程序按它查到的结果替它写报告（team_agent.go 认 errCallBudget）。
// 任务和故障自动调查没有 watched，照旧交给 Eino 的 MaxIterations，不套这一层。

// stepCounter 是一个子 Agent 调用模型的次数。WithTools 换出来的模型共用同一个。
type stepCounter struct {
	mu    sync.Mutex
	calls int
}

// stepCapModel 在调用模型前数步数，上限生效时到了 max 次就不再调用（返回 errCallBudget）。
type stepCapModel struct {
	inner   model.ToolCallingChatModel
	counter *stepCounter
	max     int
	capped  func() bool // 上限现在生不生效（team.capped）
}

func newStepCapModel(inner model.ToolCallingChatModel, max int, capped func() bool) *stepCapModel {
	return &stepCapModel{inner: inner, counter: &stepCounter{}, max: max, capped: capped}
}

// take 记一次调用；上限生效、已经调用满 max 次时不记，返回 errCallBudget。
// 先看次数再问 capped：capped 要拿对话服务的锁，次数没到就不用问。
func (m *stepCapModel) take() error {
	m.counter.mu.Lock()
	defer m.counter.mu.Unlock()
	if m.counter.calls >= m.max && m.capped() {
		return errCallBudget
	}
	m.counter.calls++
	return nil
}

func (m *stepCapModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	if err := m.take(); err != nil {
		return nil, err
	}
	return m.inner.Generate(ctx, input, opts...)
}

func (m *stepCapModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	if err := m.take(); err != nil {
		return nil, err
	}
	return m.inner.Stream(ctx, input, opts...)
}

func (m *stepCapModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	inner, err := m.inner.WithTools(tools)
	if err != nil {
		return nil, err
	}
	return &stepCapModel{inner: inner, counter: m.counter, max: m.max, capped: m.capped}, nil
}
