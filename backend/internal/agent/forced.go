package agent

import (
	"context"
	"errors"
	"log"
	"sync"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// 第一步强制查：
//
// 原则是“先决定查不查再答，不答完再推翻”。对话服务看到有迹象时（问题碰上了知识库文档的标题、
// 问“X 是什么 / 在哪 / 怎么处理”而本会话没查过 X、问到 SimpleOps 的功能），
// 让模型第一次（和第二次）调用时必须调用指定的工具，用的是接口的 tool_choice 指定函数：
//
//	{"type": "function", "function": {"name": "search_knowledge"}}
//
// 之后照常由模型自己决定。没有迹象时不强制，守住“不每轮硬塞”。
// 有的模型服务（老版本的本地服务、部分兼容接口）不认 tool_choice 指定函数，会直接报错：
// 这时这一轮不再强制，改回让模型自己决定，不让回答失败。

// forcedToolModel 是套了“前几次调用必须调用某个工具”的模型。
type forcedToolModel struct {
	inner model.ToolCallingChatModel
	state *forcedState
}

// forcedState 是一轮里共用的强制队列（WithTools 复制出来的模型也用同一份）。
type forcedState struct {
	mu       sync.Mutex
	queue    []string // 还没用掉的：第 1 个给下一次调用
	disabled bool     // 模型接口不支持指定工具，这一轮不再强制
}

// newForcedToolModel 给模型套上强制队列。names 为空时原样返回。
func newForcedToolModel(inner model.ToolCallingChatModel, names []string) model.ToolCallingChatModel {
	if len(names) == 0 {
		return inner
	}
	return &forcedToolModel{inner: inner, state: &forcedState{queue: append([]string{}, names...)}}
}

// take 取出这次调用要强制的工具：跳过本轮没有的工具；队列用完或不再强制时返回空。
func (s *forcedState) take(opts []model.Option) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.disabled {
		return ""
	}
	available := map[string]bool{}
	for _, t := range model.GetCommonOptions(&model.Options{}, opts...).Tools {
		available[t.Name] = true
	}
	for len(s.queue) > 0 {
		name := s.queue[0]
		s.queue = s.queue[1:]
		if available[name] {
			return name
		}
	}
	return ""
}

func (s *forcedState) disable() {
	s.mu.Lock()
	s.disabled, s.queue = true, nil
	s.mu.Unlock()
}

// shouldFallback：强制调用失败时要不要退回让模型自己决定。停止、超时、token 上限不算接口不支持。
func shouldFallback(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() == nil && !errors.Is(err, errTokenBudget)
}

func (m *forcedToolModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	name := m.state.take(opts)
	if name == "" {
		return m.inner.Generate(ctx, input, opts...)
	}
	msg, err := m.inner.Generate(ctx, input, withForcedTool(opts, name)...)
	if shouldFallback(ctx, err) {
		log.Printf("模型接口不支持指定工具 %s（%v），这一轮改回让模型自己决定", name, err)
		m.state.disable()
		return m.inner.Generate(ctx, input, opts...)
	}
	return msg, err
}

func (m *forcedToolModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	name := m.state.take(opts)
	if name == "" {
		return m.inner.Stream(ctx, input, opts...)
	}
	stream, err := m.inner.Stream(ctx, input, withForcedTool(opts, name)...)
	if shouldFallback(ctx, err) {
		log.Printf("模型接口不支持指定工具 %s（%v），这一轮改回让模型自己决定", name, err)
		m.state.disable()
		return m.inner.Stream(ctx, input, opts...)
	}
	return stream, err
}

func (m *forcedToolModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	inner, err := m.inner.WithTools(tools)
	if err != nil {
		return nil, err
	}
	return &forcedToolModel{inner: inner, state: m.state}, nil
}

// withForcedTool 在调用选项最后加上“必须调用 name”（后面的选项覆盖前面的）。
func withForcedTool(opts []model.Option, name string) []model.Option {
	return append(append([]model.Option{}, opts...), model.WithToolChoice(schema.ToolChoiceForced, name))
}
