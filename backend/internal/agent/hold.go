package agent

import (
	"context"
	"sync"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// 本文件是“主管这一次写的字先不推给页面”。
//
// 子 Agent 还在跑、有主管还没看的新进展，或者还该先交复核时，主管这一步写的字多半是中间想法：接着还要调用工具
// （那段字会被清掉），或者答复写完马上要带着新进展重写。这时先攒着，这次输出结束、确定是最终答复（没有调用工具）
// 再一次推出去，页面上就不会出现“写了一段又没了”。其余时候照样边写边显示。
// 起因：核对 rc.18 一轮的运行记录，用户看到的“主管说一半的话就没了，并且重新生成”，是主管收到最后一份报告后
// 先写了约 500 token、同一条消息又调用了工具，页面上写出来的那段被清掉（不是复核员造成的）。
//
// 攒不攒在调用模型的那一刻定（holdModel），跟着这次输出排队交给 Runner：不能等 Runner 读到这次输出时再定——
// Eino 读完模型的输出就接着执行工具，Runner 读得慢一点，交复核这类工具可能已经执行完，再看“还该不该交复核”就晚了。

// holdQueue 是一次 Agent 运行里每次调用模型时定下的“攒不攒”，按调用的先后排队；Runner 每读到主管的一次输出取一个。
// 每次 Agent 运行（接着问、答完接着干）换一个新的，放在那次运行的 context 里，旧运行剩下的调用不会混进来。
type holdQueue struct {
	mu   sync.Mutex
	list []bool
}

func (q *holdQueue) push(v bool) {
	q.mu.Lock()
	q.list = append(q.list, v)
	q.mu.Unlock()
}

// undo 去掉最后一个（这次调用模型出错、没有输出）。
func (q *holdQueue) undo() {
	q.mu.Lock()
	if n := len(q.list); n > 0 {
		q.list = q.list[:n-1]
	}
	q.mu.Unlock()
}

// pop 取最早的一个；没有时返回 false（照常边写边显示）。
func (q *holdQueue) pop() bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.list) == 0 {
		return false
	}
	v := q.list[0]
	q.list = q.list[1:]
	return v
}

type holdQueueKey struct{}

func withHoldQueue(ctx context.Context, q *holdQueue) context.Context {
	return context.WithValue(ctx, holdQueueKey{}, q)
}

func holdQueueFrom(ctx context.Context) *holdQueue {
	q, _ := ctx.Value(holdQueueKey{}).(*holdQueue)
	return q
}

// holdModel 在每次调用主管的模型之前定这次的字攒不攒（decide 看的是这次调用的输入），放进这次运行的 holdQueue。
type holdModel struct {
	inner  model.ToolCallingChatModel
	decide func(input []*schema.Message) bool
}

func newHoldModel(inner model.ToolCallingChatModel, decide func([]*schema.Message) bool) model.ToolCallingChatModel {
	return &holdModel{inner: inner, decide: decide}
}

func (m *holdModel) mark(ctx context.Context, input []*schema.Message) *holdQueue {
	q := holdQueueFrom(ctx)
	if q != nil {
		q.push(m.decide(input))
	}
	return q
}

func (m *holdModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	q := m.mark(ctx, input)
	msg, err := m.inner.Generate(ctx, input, opts...)
	if err != nil && q != nil {
		q.undo()
	}
	return msg, err
}

func (m *holdModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	q := m.mark(ctx, input)
	stream, err := m.inner.Stream(ctx, input, opts...)
	if err != nil && q != nil {
		q.undo()
	}
	return stream, err
}

func (m *holdModel) WithTools(infos []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	inner, err := m.inner.WithTools(infos)
	if err != nil {
		return nil, err
	}
	return &holdModel{inner: inner, decide: m.decide}, nil
}
