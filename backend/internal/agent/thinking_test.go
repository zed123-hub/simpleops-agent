package agent

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// thinkStep 是 thinkingModel 一次调用的剧本：先想 think 这么久（0 表示没有思考过程），再写答复或调用工具，
// breakAfterThinking 为 true 时想完就断。
type thinkStep struct {
	think              time.Duration
	toolCall           bool
	answer             string
	breakAfterThinking bool
}

// thinkingModel 按剧本逐次回答，模拟 GLM-5.3 这类先输出思考过程的模型。
type thinkingModel struct {
	mu    sync.Mutex
	calls int
	steps []thinkStep
}

func (m *thinkingModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	return nil, errors.New("测试只用流式")
}

func (m *thinkingModel) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	m.mu.Lock()
	step := m.steps[min(m.calls, len(m.steps)-1)]
	m.calls++
	m.mu.Unlock()
	sr, sw := schema.Pipe[*schema.Message](4)
	go func() {
		defer sw.Close()
		if step.think > 0 {
			sw.Send(&schema.Message{Role: schema.Assistant, ReasoningContent: "先想想……"}, nil)
			time.Sleep(step.think)
			sw.Send(&schema.Message{Role: schema.Assistant, ReasoningContent: "想好了"}, nil)
		}
		switch {
		case step.breakAfterThinking:
			sw.Send(nil, idleErr{})
		case step.toolCall:
			tc := schema.ToolCall{ID: "c1", Function: schema.FunctionCall{Name: "check_db", Arguments: `{}`}}
			sw.Send(schema.AssistantMessage("", []schema.ToolCall{tc}), nil)
		default:
			sw.Send(&schema.Message{Role: schema.Assistant, Content: step.answer}, nil)
		}
	}()
	return sr, nil
}

func (m *thinkingModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

// thinkingDone 取出全部 thinking_done 事件的时长。
func (s *sinkLog) thinkingDone() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []time.Duration
	for _, e := range s.events {
		if d, ok := e.Data.(event.ThinkingDone); ok && e.Type == event.TypeThinkingDone {
			out = append(out, time.Duration(d.DurationMS)*time.Millisecond)
		}
	}
	return out
}

// 先想再调用工具、再想再写答复：每次想完各推一条 thinking_done（在工具调用、正文之前），本轮总时长是两次之和。
func TestThinkingDurationPerCall(t *testing.T) {
	m := &thinkingModel{steps: []thinkStep{
		{think: 40 * time.Millisecond, toolCall: true},
		{think: 60 * time.Millisecond, answer: "8 个连接 [E1]。"},
	}}
	log := &sinkLog{}
	res, err := NewRunner(nil, true).Run(context.Background(), resumeInput(m, &echoTool{}), log.sink)
	if err != nil {
		t.Fatal(err)
	}
	got := log.thinkingDone()
	// 计时从 Runner 开始读这次输出算起，比测试模型开始“想”晚一点点：留 5ms 余量（满载跑全部测试时实测有 39ms）
	if len(got) != 2 || got[0] < 35*time.Millisecond || got[1] < 55*time.Millisecond {
		t.Fatalf("应推送两条 thinking_done，分别约 40ms、60ms：%v", got)
	}
	if res.Usage.Thinking < 90*time.Millisecond || res.Usage.Thinking > got[0]+got[1]+5*time.Millisecond {
		t.Fatalf("本轮思考时长应是两次之和：%v（各次 %v）", res.Usage.Thinking, got)
	}
	// 顺序：thinking → thinking_done → tool_start …… thinking → thinking_done → answer_delta
	var order []event.Type
	for _, e := range log.events {
		switch e.Type {
		case event.TypeThinking, event.TypeThinkingDone, event.TypeToolStart, event.TypeAnswerDelta:
			order = append(order, e.Type)
		}
	}
	want := []event.Type{event.TypeThinking, event.TypeThinkingDone, event.TypeToolStart,
		event.TypeThinking, event.TypeThinkingDone, event.TypeAnswerDelta}
	if len(order) != len(want) {
		t.Fatalf("事件顺序不对：%v", order)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("事件顺序不对：%v", order)
		}
	}
}

// 没有思考过程的模型：不推 thinking_done，时长为 0（页面不显示“思考了”）。
func TestNoThinkingNoDuration(t *testing.T) {
	m := &thinkingModel{steps: []thinkStep{{answer: "8 个连接。"}}}
	log := &sinkLog{}
	res, err := NewRunner(nil, true).Run(context.Background(), resumeInput(m, &echoTool{}), log.sink)
	if err != nil {
		t.Fatal(err)
	}
	if res.Usage.Thinking != 0 || log.count(event.TypeThinking) != 0 || log.count(event.TypeThinkingDone) != 0 {
		t.Fatalf("没有思考过程时不该有思考时长：%v", res.Usage.Thinking)
	}
}

// 想到一半断了、接着问后写完：断掉那次想过的时间也算进去。
func TestThinkingCountedWhenBroken(t *testing.T) {
	withFastResume(t, 3)
	m := &thinkingModel{steps: []thinkStep{
		{think: 30 * time.Millisecond, breakAfterThinking: true},
		{think: 20 * time.Millisecond, answer: "8 个连接。"},
	}}
	log := &sinkLog{}
	res, err := NewRunner(nil, true).Run(context.Background(), resumeInput(m, &echoTool{}), log.sink)
	if err != nil {
		t.Fatal(err)
	}
	// 两段各留 5ms 计时余量（原因见 TestThinkingDurationPerCall）；漏记断掉那次的话只剩 20ms 左右
	if got := log.thinkingDone(); len(got) != 2 || res.Usage.Thinking < 40*time.Millisecond {
		t.Fatalf("断掉那次的思考也要记：%v，合计 %v", got, res.Usage.Thinking)
	}
}
