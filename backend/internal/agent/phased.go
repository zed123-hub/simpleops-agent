package agent

import (
	"context"
	"errors"
	"io"
	"log"
	"sync"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// 本文件是“按阶段选模型”（查询用快模型，结论用强模型，docs/design/31-按阶段选模型.md）。
//
// 设了查询模型时，Agent 每一步先问查询模型：它要调工具，就照它的调；它不再调工具、要写答复了，
// 这份答复不用，同样的输入（全部查询结果）交给强模型（默认模型或会话选的模型）写结论。
// 所以查的那几步又快又便宜（查询模型可以是本地模型，不花钱），结论的质量由强模型保证；
// 代价是查询模型最后那份没用上的答复（一般很短）。
//
// 用量分开记：查询模型的调用在消息上打标记（phaseKey），Usage.Add 据此记进 Query 那几项；
// 没用上的那份答复不会出现在 Agent 的事件里，由这里记着，Runner 最后并进本轮用量（discardedUsage）。

// phaseKey 是查询模型输出的消息上的标记（schema.Message.Extra），Usage.Add 看到它就把用量记在查询模型名下。
const phaseKey = "simpleops_phase"

// phaseQuery 是 phaseKey 的值。
const phaseQuery = "query"

// phasedModel 先问查询模型，它要写答复时改由强模型写。
type phasedModel struct {
	query  model.ToolCallingChatModel
	answer model.ToolCallingChatModel
	// discarded 记着查询模型写了、但没用上的答复的用量；WithTools 换出来的新模型和原来的共用一份。
	discarded *discardedUsage
}

// discardedUsage 是没用上的答复的用量（并发安全）。
type discardedUsage struct {
	mu    sync.Mutex
	usage Usage
}

// newPhasedModel 在设了查询模型时返回包好的模型，否则原样返回 answer。
func newPhasedModel(query, answer model.ToolCallingChatModel) model.ToolCallingChatModel {
	if query == nil {
		return answer
	}
	return &phasedModel{query: query, answer: answer, discarded: &discardedUsage{}}
}

// discardedUsage 返回查询模型没用上的那些答复的用量（Calls 和 token 都记在 Query 那几项里）。
func (m *phasedModel) discardedUsage() Usage {
	m.discarded.mu.Lock()
	defer m.discarded.mu.Unlock()
	return m.discarded.usage
}

// discard 记下一份没用上的答复的用量。
func (m *phasedModel) discard(msg *schema.Message) {
	if msg == nil {
		msg = &schema.Message{}
	}
	markQuery(msg)
	m.discarded.mu.Lock()
	m.discarded.usage.Add(msg)
	m.discarded.mu.Unlock()
}

// discardBroken 记下查询模型输出读到一半断掉的那次调用（chunks 为 nil 表示请求一开始就失败了，不计费）。
func (m *phasedModel) discardBroken(input []*schema.Message, opts []model.Option, chunks []*schema.Message) {
	if chunks == nil {
		return
	}
	partial, _ := schema.ConcatMessages(chunks)
	if reportsUsage(partial) {
		m.discard(partial)
		return
	}
	out := 0
	if partial != nil {
		out = estimateMessages([]*schema.Message{partial})
	}
	m.discarded.mu.Lock()
	m.discarded.usage.addEstimatedQuery(estimateMessages(input)+max(toolsIn(opts), 0), out)
	m.discarded.mu.Unlock()
}

// fallBack 判断查询模型出错时要不要改由强模型来做这一步：停止、到了上限照常返回错误，别的错误（查询模型
// 连不上、不认某个参数等）不让整轮失败。
func fallBack(ctx context.Context, err error) bool {
	return ctx.Err() == nil && !errors.Is(err, errTokenBudget) && !errors.Is(err, errCallBudget)
}

func (m *phasedModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	msg, err := m.query.Generate(ctx, input, opts...)
	if err != nil {
		if !fallBack(ctx, err) {
			return nil, err
		}
		log.Printf("查询模型出错，这一步改用写结论的模型：%v", err)
		return m.answer.Generate(ctx, input, opts...)
	}
	if msg != nil && len(msg.ToolCalls) > 0 {
		markQuery(msg)
		return msg, nil
	}
	m.discard(msg)
	return m.answer.Generate(withAnswerStep(ctx), input, opts...)
}

// Stream 先把查询模型的输出读完（要知道它是调工具还是写答复）：调工具就把读到的原样交回去，
// 写答复就不用，改为把强模型的输出逐字交回去（页面上看到的是强模型在写）。
func (m *phasedModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	chunks, err := readAll(ctx, m.query, input, opts)
	if err != nil {
		m.discardBroken(input, opts, chunks)
		if !fallBack(ctx, err) {
			return nil, err
		}
		log.Printf("查询模型出错，这一步改用写结论的模型：%v", err)
		return m.answer.Stream(ctx, input, opts...)
	}
	msg, _ := schema.ConcatMessages(chunks)
	if msg != nil && len(msg.ToolCalls) > 0 {
		markQuery(chunks[0]) // 只标第一块：合并时 Extra 里同名的字符串会被拼起来
		return schema.StreamReaderFromArray(chunks), nil
	}
	m.discard(msg)
	return m.answer.Stream(withAnswerStep(ctx), input, opts...)
}

// readAll 调用一次流式输出并读完。读到一半断了时，已经收到的部分（可能是空的，不是 nil）和错误一起返回。
func readAll(ctx context.Context, cm model.ToolCallingChatModel, input []*schema.Message, opts []model.Option) ([]*schema.Message, error) {
	stream, err := cm.Stream(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	chunks := []*schema.Message{}
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return chunks, err
		}
		if chunk != nil {
			chunks = append(chunks, chunk)
		}
	}
	if len(chunks) == 0 {
		return nil, errors.New("查询模型返回了空消息")
	}
	return chunks, nil
}

// markQuery 给查询模型输出的消息打上标记。
func markQuery(msg *schema.Message) {
	if msg.Extra == nil {
		msg.Extra = map[string]any{}
	}
	msg.Extra[phaseKey] = phaseQuery
}

// fromQuery 判断一条消息是不是查询模型输出的。
func fromQuery(msg *schema.Message) bool {
	if msg == nil || msg.Extra == nil {
		return false
	}
	v, _ := msg.Extra[phaseKey].(string)
	return v == phaseQuery
}

func (m *phasedModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	query, err := m.query.WithTools(tools)
	if err != nil {
		return nil, err
	}
	answer, err := m.answer.WithTools(tools)
	if err != nil {
		return nil, err
	}
	return &phasedModel{query: query, answer: answer, discarded: m.discarded}, nil
}
