package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// idleErr 模拟 llm 包的流空闲超时（实现 Resumable）。
type idleErr struct{}

func (idleErr) Error() string {
	return "模型长时间没有输出：等模型继续输出等了 5m0s"
}
func (idleErr) Resumable() bool { return true }

// echoTool 是一个只会回“查到了”的工具，记下被调用了几次。
type echoTool struct {
	mu    sync.Mutex
	calls int
}

func (t *echoTool) Info(context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: "check_db", Desc: "查数据库"}, nil
}

func (t *echoTool) InvokableRun(context.Context, string, ...tool.Option) (string, error) {
	t.mu.Lock()
	t.calls++
	t.mu.Unlock()
	return `{"status":"ok","summary":"连接 8 个","evidence_ids":["E1"]}`, nil
}

// breakingModel 按剧本回答：第 1 次调用发出一个工具调用；之后每次先写半句再断（breaks 次），最后一次写完整答复。
// 记下每次收到的消息，用来确认接着问时带上了已经查到的结果。
type breakingModel struct {
	mu     sync.Mutex
	calls  int
	breaks int
	inputs [][]*schema.Message
	err    error // 断的时候报的错，默认 idleErr
}

func (m *breakingModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	return nil, errors.New("测试只用流式")
}

func (m *breakingModel) Stream(_ context.Context, input []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	m.mu.Lock()
	m.calls++
	call := m.calls
	m.inputs = append(m.inputs, input)
	m.mu.Unlock()
	if call == 1 {
		tc := schema.ToolCall{ID: "c1", Function: schema.FunctionCall{Name: "check_db", Arguments: `{}`}}
		return schema.StreamReaderFromArray([]*schema.Message{schema.AssistantMessage("", []schema.ToolCall{tc})}), nil
	}
	sr, sw := schema.Pipe[*schema.Message](4)
	go func() {
		defer sw.Close()
		// 思考过程（不显示）
		sw.Send(&schema.Message{Role: schema.Assistant, ReasoningContent: "先看看连接数……"}, nil)
		sw.Send(&schema.Message{Role: schema.Assistant, Content: "现在有 8 个连接，"}, nil)
		if call-1 <= m.breaks {
			err := m.err
			if err == nil {
				err = idleErr{}
			}
			sw.Send(nil, err)
			return
		}
		sw.Send(&schema.Message{Role: schema.Assistant, Content: "都是正常的程序连接 [E1]。"}, nil)
	}()
	return sr, nil
}

func (m *breakingModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func resumeInput(m model.ToolCallingChatModel, et *echoTool) TurnInput {
	return TurnInput{
		Project:  &inventory.Project{ID: "demo", Name: "演示项目"},
		Env:      &inventory.Environment{ID: "dev", Name: "开发环境", Timezone: "Asia/Tokyo"},
		Scope:    inventory.Scope{ProjectID: "demo", Environment: "dev"},
		Question: "数据库现在有多少连接？",
		Tools:    &tools.Toolset{Tools: []tool.BaseTool{et}},
		Model:    ModelChoice{Name: "测试模型", Model: m},
	}
}

type sinkLog struct {
	mu     sync.Mutex
	events []event.Event
}

func (s *sinkLog) sink(e event.Event) { s.mu.Lock(); s.events = append(s.events, e); s.mu.Unlock() }

func (s *sinkLog) count(t event.Type) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, e := range s.events {
		if e.Type == t {
			n++
		}
	}
	return n
}

func withFastResume(t *testing.T, n int) {
	t.Helper()
	old := streamRetryWaits
	streamRetryWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	SetStreamRetries(n)
	t.Cleanup(func() { streamRetryWaits = old; SetStreamRetries(len(old)) })
}

// 最终答复写到一半断了：接着问一次就写完；查过的工具不再查，第二次请求里带着第一次的工具调用和结果。
func TestRunResumesAfterMidStreamBreak(t *testing.T) {
	withFastResume(t, 3)
	m := &breakingModel{breaks: 1}
	et := &echoTool{}
	log := &sinkLog{}
	res, err := NewRunner(nil, true).Run(context.Background(), resumeInput(m, et), log.sink)
	if err != nil {
		t.Fatalf("接着问一次就该成功：%v", err)
	}
	if res.Answer != "现在有 8 个连接，都是正常的程序连接 [E1]。" {
		t.Fatalf("答复不对：%q", res.Answer)
	}
	if et.calls != 1 {
		t.Fatalf("工具应该只查一次，实际 %d 次", et.calls)
	}
	if m.calls != 3 {
		t.Fatalf("模型应调用 3 次（工具调用、断、接着问），实际 %d 次", m.calls)
	}
	last := m.inputs[2]
	var sawCall, sawResult bool
	for _, msg := range last {
		if msg.Role == schema.Assistant && len(msg.ToolCalls) == 1 && msg.ToolCalls[0].ID == "c1" {
			sawCall = true
		}
		if msg.Role == schema.Tool && msg.ToolCallID == "c1" && strings.Contains(msg.Content, "连接 8 个") {
			sawResult = true
		}
	}
	if !sawCall || !sawResult {
		t.Fatalf("接着问时应带上已经完成的工具调用和结果：调用 %v、结果 %v", sawCall, sawResult)
	}
	if log.count(event.TypeRetrying) != 1 || log.count(event.TypeDraftReset) < 1 {
		t.Fatalf("应推送 1 次重试提醒并清掉断掉的半段：retrying %d、draft_reset %d",
			log.count(event.TypeRetrying), log.count(event.TypeDraftReset))
	}
	if log.count(event.TypeThinking) == 0 {
		t.Fatal("模型输出思考过程时应推送 thinking")
	}
	// 断掉的那次也算一次调用，token 拿不到厂商的数，按发出去的内容和收到的半句估算
	if res.Usage.Calls != 3 || res.Usage.EstimatedTokens == 0 || res.Usage.Total() < res.Usage.EstimatedTokens {
		t.Fatalf("断掉的调用应该估算记进用量：%+v", res.Usage)
	}
}

// 一直断：重试次数用完后，用已经查到的结果整理阶段性答复（这一步也断时保留已经写出的文字），并照常报错。
func TestRunGivesUpWithPartialAnswer(t *testing.T) {
	withFastResume(t, 2)
	m := &breakingModel{breaks: 100}
	et := &echoTool{}
	res, err := NewRunner(nil, true).Run(context.Background(), resumeInput(m, et), (&sinkLog{}).sink)
	if err == nil {
		t.Fatal("一直断应该报错")
	}
	// 第 1 次工具调用 + 1 次断 + 2 次接着问 + 1 次整理阶段性答复（也断）= 5 次
	if m.calls != 5 {
		t.Fatalf("模型应调用 5 次，实际 %d 次", m.calls)
	}
	// 后 4 次都断了，都按估算记进用量
	if res.Usage.Calls != 5 || res.Usage.EstimatedTokens == 0 {
		t.Fatalf("断掉的 4 次调用都应记进用量：%+v", res.Usage)
	}
	if !strings.HasPrefix(res.Answer, "现在有 8 个连接，") || !strings.Contains(res.Answer, "中断了") {
		t.Fatalf("应保留已经写出的文字并注明中断：%q", res.Answer)
	}
}

// 不是“可以接着问”的错误（例如参数不对）：不重试，已经写出的文字照样保留。
func TestRunKeepsPartialOnOtherErrors(t *testing.T) {
	withFastResume(t, 3)
	m := &breakingModel{breaks: 1, err: errors.New("invalid request")}
	res, err := NewRunner(nil, true).Run(context.Background(), resumeInput(m, &echoTool{}), (&sinkLog{}).sink)
	if err == nil || m.calls != 2 {
		t.Fatalf("应该不重试直接报错：err=%v、调用 %d 次", err, m.calls)
	}
	if !strings.HasPrefix(res.Answer, "现在有 8 个连接，") {
		t.Fatalf("已经写出的文字应该保留：%q", res.Answer)
	}
}

// 用户点了停止：不算“可以接着问”。
func TestResumableReasonIgnoresCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if r := resumableReason(ctx, idleErr{}); r != "" {
		t.Fatalf("停止后不应重试：%q", r)
	}
	if r := resumableReason(context.Background(), errors.New("read: connection reset by peer")); r == "" {
		t.Fatal("连接被重置应该可以接着问")
	}
	if r := resumableReason(context.Background(), errors.New("400 bad request")); r != "" {
		t.Fatalf("参数错误不应重试：%q", r)
	}
}

// 重试次数用完、整理阶段性答复成功：答复开头说明断过，带着已经查到的结果写结论；照常报错，页面上能看到断过。
func TestRunGivesUpWithStagedAnswer(t *testing.T) {
	withFastResume(t, 2)
	m := &breakingModel{breaks: 3} // 第 2～4 次断，第 5 次（整理阶段性答复）写完
	res, err := NewRunner(nil, true).Run(context.Background(), resumeInput(m, &echoTool{}), (&sinkLog{}).sink)
	if err == nil || !strings.Contains(err.Error(), "阶段性答复") {
		t.Fatalf("应报错并说明已给出阶段性答复：%v", err)
	}
	if !res.Partial || !strings.HasPrefix(res.Answer, "> 模型输出多次中断") || !strings.Contains(res.Answer, "[E1]") {
		t.Fatalf("应是带说明的阶段性答复：partial=%v %q", res.Partial, res.Answer)
	}
	last := m.inputs[len(m.inputs)-1]
	if p := last[len(last)-1].Content; !strings.Contains(p, "模型输出多次中断") || !strings.Contains(p, "连接 8 个") {
		t.Fatalf("整理阶段性答复的提示应说明原因并带上查询结果：%q", p)
	}
}

// 后台调用（记忆摘要等）打开逐字输出时按逐字输出调用、拼成完整答复；中途断了照样报错。
func TestRunnerGenerateUsesStream(t *testing.T) {
	r := NewRunner(nil, true)
	m := &breakingModel{calls: 1} // 跳过“第一次调用工具”，直接写答复
	msg, err := r.Generate(context.Background(), m, []*schema.Message{schema.UserMessage("连接数正常吗")})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "现在有 8 个连接，都是正常的程序连接 [E1]。" || msg.ReasoningContent == "" {
		t.Fatalf("拼出来的答复不对：%q / %q", msg.Content, msg.ReasoningContent)
	}
	broken := &breakingModel{calls: 1, breaks: 1}
	if _, err := r.Generate(context.Background(), broken, nil); !errors.As(err, new(idleErr)) {
		t.Fatalf("中途断了应该报错，实际 %v", err)
	}
	// 不逐字输出时直接 Generate（breakingModel 的 Generate 会报错）
	if _, err := NewRunner(nil, false).Generate(context.Background(), m, nil); err == nil {
		t.Fatal("不逐字输出时应该走 Generate")
	}
}
