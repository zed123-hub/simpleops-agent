package agent

// 安全审查第 2 轮的反例测试，写法是“应该怎样”，都已修好。
// 修之前：R6 两个子测试都失败（10 万上限用掉 119,500；30 万上限用掉 452,500），R7 失败（一轮派出 16 个子 Agent）。
// 同时修了 N1（子 Agent 每次都带输出上限，最多 subAgentStepCap）、N2（整轮子 Agent 总数上限）。
// 依赖 team_test.go 里的 roleOf、call、say、tc、contentHas、teamInput、newHostTool、sinkLog。

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// outModel 是能看到调用选项的假模型：子 Agent 不带 max_tokens 时按推理模型的厂商默认输出（32K）写满，
// 带了就最多写到 max_tokens。主管按 fn 走。
type outModel struct {
	mu    sync.Mutex
	calls map[string]int
	caps  map[string][]int // 每个角色每次调用收到的 max_tokens（-1 表示没带）
	fn    func(role string, n int, input []*schema.Message, limit int) *schema.Message
}

func (m *outModel) WithTools(_ []*schema.ToolInfo) (model.ToolCallingChatModel, error) { return m, nil }

func (m *outModel) Generate(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	role := roleOf(input)
	limit := -1
	if o := model.GetCommonOptions(&model.Options{}, opts...); o.MaxTokens != nil {
		limit = *o.MaxTokens
	}
	m.mu.Lock()
	m.calls[role]++
	n := m.calls[role]
	m.caps[role] = append(m.caps[role], limit)
	m.mu.Unlock()
	return m.fn(role, n, input, limit), nil
}

func (m *outModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

func withUsage(msg *schema.Message, in, out int) *schema.Message {
	msg.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: in, CompletionTokens: out, TotalTokens: in + out}}
	return msg
}

// R6（F2 剩下的）：无人值守、上限 10 万。子 Agent 领到 2 万、输入只有几千时，剩下的超过 1.6 万就不带 max_tokens，
// 推理模型一次按厂商默认写 32K，整轮还是会超过上限。
func TestReviewR2SubAgentUncappedOutput(t *testing.T) {
	// 上限 10 万：子 Agent 领到保底的 2 万；输入 5 千、推理模型默认写 32K
	t.Run("cap100k", func(t *testing.T) { runUncappedOutput(t, 100000, 5000, 32000) })
	// 上限 30 万（完整调查的量）：每个子 Agent 领到约 4.2 万；输入 1 万、模型不设上限时写 64K
	t.Run("cap300k", func(t *testing.T) { runUncappedOutput(t, 300000, 10000, 64000) })
}

func runUncappedOutput(t *testing.T, capTokens, subIn, subOut int) {
	ht := newHostTool()
	m := &outModel{calls: map[string]int{}, caps: map[string][]int{}}
	m.fn = func(role string, n int, input []*schema.Message, limit int) *schema.Message {
		if strings.HasPrefix(role, "A") {
			out := subOut // 不带 max_tokens 时模型一次写多少
			if limit >= 0 && limit < out {
				out = limit
			}
			if n == 1 {
				time.Sleep(200 * time.Millisecond) // 真模型要几秒：让主管这一步的派活都先登记完
				return withUsage(call(role+"-1", tc("check_host", `{"host":"`+role+`"}`)), subIn, out)
			}
			return withUsage(say("报告：完成"), subIn, min(out, 500))
		}
		if n == 1 {
			var calls [][2]string
			for i := 1; i <= 6; i++ {
				calls = append(calls, tc(NameDispatchAgent, fmt.Sprintf(`{"title":"查 %d","goal":"g"}`, i)))
			}
			calls = append(calls, tc(NameWaitAgents, `{"seconds":5}`))
			return withUsage(call("m1", calls...), 8000, 500)
		}
		if contentHas(input, "交了报告") {
			return withUsage(say("结论"), 3000, 200)
		}
		return withUsage(call(fmt.Sprintf("m%d", n), tc(NameWaitAgents, `{"seconds":5}`)), 3000, 100)
	}
	in := teamInput(m, ht, nil)
	in.Limits = Limits{MaxTokens: capTokens, MaxIterations: 10}
	res, err := NewRunner(nil, false).Run(context.Background(), in, (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	total := res.Usage.Total()
	t.Logf("整轮上限 %d，实际用掉 %d；Partial=%v", capTokens, total, res.Partial)
	for _, a := range res.Agents {
		m.mu.Lock()
		t.Logf("  %s tokens=%d status=%s max_tokens=%v", a.ID, a.Tokens, a.Status, m.caps[a.ID])
		m.mu.Unlock()
	}
	if total > capTokens {
		t.Fatalf("整轮用量 %d 超过了上限 %d", total, capTokens)
	}
}

// R7（“最多两批”）：只要有一个子 Agent 一直在跑，后派的都不算新的一批，整轮能一个接一个派下去，
// 子 Agent 总数不受“两批 × 同时 6 个”约束。
func TestReviewR2RollingDispatch(t *testing.T) {
	ht := newHostTool()
	slow := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(slow) }) }
	defer release()
	m := &outModel{calls: map[string]int{}, caps: map[string][]int{}}
	m.fn = func(role string, n int, input []*schema.Message, _ int) *schema.Message {
		if role == "A1" && n == 1 {
			select {
			case <-slow:
			case <-time.After(20 * time.Second):
			}
			return say("报告：A1 完成")
		}
		if strings.HasPrefix(role, "A") {
			return say("报告：完成")
		}
		if n == 1 {
			return call("m1", tc(NameDispatchAgent, `{"title":"慢的","goal":"g"}`),
				tc(NameDispatchAgent, `{"title":"快的","goal":"g"}`), tc(NameWaitAgents, `{"seconds":1}`))
		}
		if n <= 6 {
			return call(fmt.Sprintf("m%d", n),
				tc(NameDispatchAgent, fmt.Sprintf(`{"title":"第 %d 步 a","goal":"g"}`, n)),
				tc(NameDispatchAgent, fmt.Sprintf(`{"title":"第 %d 步 b","goal":"g"}`, n)),
				tc(NameDispatchAgent, fmt.Sprintf(`{"title":"第 %d 步 c","goal":"g"}`, n)),
				tc(NameWaitAgents, `{"seconds":1}`))
		}
		release()
		if contentHas(input, "A1 完成") {
			return say("结论")
		}
		return call(fmt.Sprintf("m%d", n), tc(NameWaitAgents, `{"seconds":5}`))
	}
	in := teamInput(m, ht, nil)
	res, err := NewRunner(nil, false).Run(context.Background(), in, (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("一共派出 %d 个子 Agent", len(res.Agents))
	if len(res.Agents) > maxDispatchRounds*6 {
		t.Fatalf("整轮最多 %d 批、每批最多 6 个，却派出了 %d 个", maxDispatchRounds, len(res.Agents))
	}
}
