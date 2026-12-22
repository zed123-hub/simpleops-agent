package agent

// 独立安全审查（“复核员改到写答复之前”）写的反例测试，原样收进来（只改了 check 的返回值个数，
// 和 R1 的上限多留复核员的输出上限，见那里的说明）。修好之前这几条都失败。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// sizeModel 按输入的实际大小报用量（输入 = 消息估算 + 工具定义估算，和 budgetGuard 的估算一致，比例是 1），
// 输出按脚本给的长度写：带了 max_tokens 就最多写到 max_tokens（结束原因 length），没带就写满（模拟不设输出上限的推理模型）。
type sizeModel struct {
	mu    sync.Mutex
	calls map[string]int
	caps  map[string][]int // 每次调用收到的 max_tokens，-1 表示没带
	used  int              // 报告过的总用量
	fn    func(role string, n int) (*schema.Message, int)
}

func newSizeModel(fn func(role string, n int) (*schema.Message, int)) *sizeModel {
	return &sizeModel{calls: map[string]int{}, caps: map[string][]int{}, fn: fn}
}

func (m *sizeModel) gen(input []*schema.Message, opts []model.Option) *schema.Message {
	role := roleOf(input)
	options := model.GetCommonOptions(&model.Options{}, opts...)
	prompt := estimateMessages(input) + estimateTools(options.Tools)
	m.mu.Lock()
	m.calls[role]++
	n := m.calls[role]
	m.mu.Unlock()
	msg, want := m.fn(role, n)
	out, limit := want, -1
	if options.MaxTokens != nil {
		limit = *options.MaxTokens
		out = min(out, limit)
	}
	msg.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: prompt, CompletionTokens: out, TotalTokens: prompt + out}}
	if out < want {
		msg.ResponseMeta.FinishReason = "length"
	}
	m.mu.Lock()
	m.caps[role] = append(m.caps[role], limit)
	m.used += prompt + out
	m.mu.Unlock()
	return msg
}

func (m *sizeModel) Generate(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	return m.gen(input, opts), nil
}

func (m *sizeModel) Stream(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return schema.StreamReaderFromArray([]*schema.Message{m.gen(input, opts)}), nil
}

func (m *sizeModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) { return m, nil }

func (m *sizeModel) snapshot() (used int, caps map[string][]int, calls map[string]int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	caps = map[string][]int{}
	for k, v := range m.caps {
		caps[k] = append([]int(nil), v...)
	}
	calls = map[string]int{}
	for k, v := range m.calls {
		calls[k] = v
	}
	return m.used, caps, calls
}

// bigTool 是只读查询工具，每次返回一大段结果（日志、指标这类）。
type bigTool struct {
	recorder *evidence.Recorder
	size     int
}

func (t *bigTool) Info(context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: "check_host", Desc: "查一台主机的状态"}, nil
}

func (t *bigTool) InvokableRun(_ context.Context, args string, _ ...tool.Option) (string, error) {
	var in struct{ Host string }
	_ = json.Unmarshal([]byte(args), &in)
	ev := t.recorder.Add(evidence.Evidence{Title: "check_host " + in.Host, Target: in.Host})
	out, _ := json.Marshal(tools.Output{Status: string(evidence.StatusOK), Summary: in.Host + " 正常", EvidenceIDs: []string{ev.ID},
		Data: strings.Repeat("磁", t.size)})
	return string(out), nil
}

// reviewFirstScript：查 3 次（每次结果很大）→ 交复核 → 复核通过后补查一次（这一步模型想得很长：want 个 token）→ 写答复。
func reviewFirstScript(want int) func(role string, n int) (*schema.Message, int) {
	return func(role string, n int) (*schema.Message, int) {
		if role == "review" {
			return say(`{"ok": true, "issues": []}`), 50
		}
		switch n {
		case 1, 2, 3:
			return call(fmt.Sprintf("m%d", n), tc("check_host", fmt.Sprintf(`{"host":"h%d"}`, n))), 100
		case 4:
			return call("m4", tc(NameReviewFindings, `{"points":["h1～h3 正常 [E1][E2][E3]"]}`)), 100
		case 5:
			return call("m5", tc("check_host", `{"host":"db01"}`)), want
		}
		return say("h1～h3 正常 [E1][E2][E3]，db01 正常 [E4]。"), 300
	}
}

func reviewFirstInput(m model.ToolCallingChatModel, cap int) TurnInput {
	rec := evidence.NewRecorder()
	return TurnInput{
		Project:  &inventory.Project{ID: "demo", Name: "演示项目"},
		Env:      &inventory.Environment{ID: "dev", Name: "开发环境", Timezone: "Asia/Tokyo"},
		Scope:    inventory.Scope{ProjectID: "demo", Environment: "dev"},
		Question: "h1～h3 和 db01 为什么慢？",
		Tools:    &tools.Toolset{Tools: []tool.BaseTool{&bigTool{recorder: rec, size: 8000}}},
		Model:    ModelChoice{Name: "测试模型", Model: m},
		Team:     TeamOptions{Enabled: true, Review: true},
		Limits:   Limits{MaxIterations: 20, MaxTokens: cap}, // 任务、故障自动调查：从头到尾没人看着，上限一直生效
		Trace:    NewTrace(nil),
		Recorder: rec,
	}
}

// R1：复核员的用量记进额度时，把主管的“上一次真实输入”换成了复核员那一次的（budgetGuard.record 改 lastPrompt）。
// 复核后主管下一次调用的输入被少估了几万，快到上限时本该限制输出长度（stepCap）却没限，想得长的模型一步就冲过上限。
// 应该怎样：复核以后主管的下一步照样按自己的真实输入估算，离上限近时带 max_tokens，整轮不超过上限。
func TestReviewFirstR1ReviewerKeepsSupervisorEstimate(t *testing.T) {
	const want = 60000
	// 先用很大的上限走一遍，量出复核前用掉多少、复核后主管那一步的输入多大
	probe := newSizeModel(reviewFirstScript(want))
	if _, err := NewRunner(nil, false).Run(context.Background(), reviewFirstInput(probe, 10_000_000), (&sinkLog{}).sink); err != nil {
		t.Fatal(err)
	}
	if probe.calls["review"] != 1 {
		t.Fatalf("测试前提：应复核一次，实际 %d 次", probe.calls["review"])
	}
	// 再走一遍，记下主管每次调用的输入大小（和 sizeModel 同一算法）
	var p5 int
	{
		m := newSizeModel(reviewFirstScript(want))
		var mu sync.Mutex
		var prompts []int
		wrapped := &spyPrompt{inner: m, on: func(role string, prompt int) {
			if role == "main" {
				mu.Lock()
				prompts = append(prompts, prompt)
				mu.Unlock()
			}
		}}
		if _, err := NewRunner(nil, false).Run(context.Background(), reviewFirstInput(wrapped, 10_000_000), (&sinkLog{}).sink); err != nil {
			t.Fatal(err)
		}
		p5 = prompts[4]
	}
	// 复核前四次主管调用 + 一次复核的总用量
	before := 0
	{
		m := newSizeModel(func(role string, n int) (*schema.Message, int) {
			msg, w := reviewFirstScript(want)(role, n)
			if role == "main" && n == 5 {
				return say("停"), 0
			}
			return msg, w
		})
		if _, err := NewRunner(nil, false).Run(context.Background(), reviewFirstInput(m, 10_000_000), (&sinkLog{}).sink); err != nil {
			t.Fatal(err)
		}
		before = m.used - p5
	}
	// 上限定在：复核后主管这一步真实只剩几千可写（扣掉这一步的输入、最后整理答复的输入和输出），应带 max_tokens
	// （修 R3 时给复核员留了思考余量，复核要放得下它的输出上限 reviewOutputTokens，所以多留这一份；
	// 复核员实际只写几十个 token，复核以后主管这一步仍然只剩一万出头，照样该带 max_tokens）
	limit := before + p5 + p5 + reserveAnswerOutput + 4000 + reviewOutputTokens
	m := newSizeModel(reviewFirstScript(want))
	res, err := NewRunner(nil, false).Run(context.Background(), reviewFirstInput(m, limit), (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	used, caps, calls := m.snapshot()
	t.Logf("上限 %d，复核前用掉 %d，主管第 5 次输入 %d；实际总用量 %d；主管每次的 max_tokens %v；复核 %d 次；partial=%v",
		limit, before, p5, used, caps["main"], calls["review"], res.Partial)
	if calls["review"] != 1 {
		t.Fatalf("测试前提：这个上限下复核应放得下（复核 %d 次）", calls["review"])
	}
	if len(caps["main"]) >= 5 && caps["main"][4] < 0 {
		t.Errorf("复核以后主管这一步离上限只剩几千，应带 max_tokens，实际没带（估算被复核员那一次带偏了）")
	}
	if used > limit {
		t.Errorf("整轮用量 %d 超过了上限 %d（超出 %d）", used, limit, used-limit)
	}
}

// spyPrompt 包一层，记下每次调用的输入大小（和 sizeModel 同一算法）。
type spyPrompt struct {
	inner *sizeModel
	on    func(role string, prompt int)
}

func (s *spyPrompt) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	options := model.GetCommonOptions(&model.Options{}, opts...)
	s.on(roleOf(input), estimateMessages(input)+estimateTools(options.Tools))
	return s.inner.Generate(ctx, input, opts...)
}

func (s *spyPrompt) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	options := model.GetCommonOptions(&model.Options{}, opts...)
	s.on(roleOf(input), estimateMessages(input)+estimateTools(options.Tools))
	return s.inner.Stream(ctx, input, opts...)
}

func (s *spyPrompt) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) { return s, nil }

// R1 的机制（单元级）：复核员一次调用记进额度以后，主管下一次调用的输入估算不该变成复核员那一次的输入。
func TestReviewFirstR1GuardCalibration(t *testing.T) {
	big := []*schema.Message{schema.SystemMessage(strings.Repeat("规", 2000)), schema.UserMessage("问"),
		schema.ToolMessage(strings.Repeat("磁", 30000), "c1")}
	g := &budgetGuard{max: 1_000_000}
	if _, err := g.before(big, 0); err != nil {
		t.Fatal(err)
	}
	real := estimateMessages(big)
	g.record(&schema.TokenUsage{PromptTokens: real, CompletionTokens: 100}, false, false)
	next := append(append([]*schema.Message(nil), big...), schema.AssistantMessage("", nil), schema.ToolMessage("复核通过", "c2"))
	g.mu.Lock()
	want := g.estimateInput(next)
	g.mu.Unlock()
	// 复核员：输入只有一两千
	recordUsage(g, &schema.Message{ResponseMeta: &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: 1500, CompletionTokens: 50}}}, false)
	g.mu.Lock()
	got := g.estimateInput(next)
	g.mu.Unlock()
	if got < want {
		t.Fatalf("复核员记账以后，主管下一次的输入估算从 %d 掉到了 %d（少估 %d）", want, got, want-got)
	}
}

// R2：同一步里并发交两次复核（Eino 默认并行执行同一步的工具调用），额度检查各算各的，
// 只放得下一次的额度被复核两次，吃掉留给写答复的那份。应该怎样：同时只有一次复核在查，或者检查和记账在一起。
func TestReviewFirstR2ParallelReviewsShareBudget(t *testing.T) {
	slow := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		time.Sleep(100 * time.Millisecond)
		return say(`{"ok": true}`)
	})
	g := &budgetGuard{max: 200000}
	rd := &reviewDesk{reviewer: ModelChoice{Name: "查询模型", Model: slow}, question: "db01 慢吗", guard: g, trace: NewTrace(nil)}
	input := []*schema.Message{
		schema.SystemMessage(prompts.Text("agent/review-system.md")),
		schema.UserMessage(prompts.Render("agent/review-input.tmpl", map[string]any{
			"Question": "db01 慢吗", "Points": []string{"db01 正常 [E1]"}, "Unresolved": "", "Evidence": reviewEvidence(nil),
		})),
	}
	one := g.EstimateInput(input) + reviewOutputTokens
	// 让剩下的“复核之外的余量”只够复核一次：先记一笔用量
	spare, _ := g.spareAfterNext(nil)
	g.mu.Lock()
	g.used = spare - one - 200
	g.mu.Unlock()
	if s, _ := g.spareAfterNext(nil); s < one || s >= 2*one {
		t.Fatalf("测试前提：余量应只够一次复核（余量 %d，一次 %d）", s, one)
	}
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = rd.check(context.Background(), []string{"db01 正常 [E1]"}, "")
		}()
	}
	wg.Wait()
	if n := slow.count("review"); n > 1 {
		t.Fatalf("余量只够复核一次，同一步并发交两次却调用了复核员 %d 次（第二次吃的是留给写答复的额度）", n)
	}
}

// R3：复核员的输出解析不出结论（思考型模型 800 token 想完就到顶、正文为空，或者没按 JSON 写）时，被当成“复核通过”，
// 页面上显示“没发现问题”、主管被告知“复核通过、不要再加新结论”。应该怎样：当成“没查成”，如实显示。
func TestReviewFirstR3UnparsedVerdictIsNotPass(t *testing.T) {
	cases := map[string]*schema.Message{
		"想完就到顶、正文为空": {Role: schema.Assistant, Content: "", ReasoningContent: strings.Repeat("想", 800),
			ResponseMeta: &schema.ResponseMeta{FinishReason: "length", Usage: &schema.TokenUsage{PromptTokens: 900, CompletionTokens: 800}}},
		"没按 JSON 写": {Role: schema.Assistant, Content: "第 2 条要点在证据里找不到依据，建议补查 db01。",
			ResponseMeta: &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: 900, CompletionTokens: 40}}},
	}
	for name, out := range cases {
		m := newScript(func(role string, n int, input []*schema.Message) *schema.Message { c := *out; return &c })
		log := &sinkLog{}
		rd := &reviewDesk{reviewer: ModelChoice{Name: "查询模型", Model: m}, question: "db01 慢吗", trace: NewTrace(nil), sink: log.sink}
		got, _ := rd.check(context.Background(), []string{"db01 正常 [E1]", "web01 磁盘满了"}, "")
		if strings.Contains(got, "复核通过") || strings.Contains(log.activities()["review"].Status, "没发现问题") {
			t.Errorf("%s：复核员没给出结论，不该算通过：%s / 小字提示 %q", name, got, log.activities()["review"].Status)
		}
	}
}

// R4：unresolved（没查清的部分）不限长度，原样进复核员的输入（points 限了 12 条 × 300 字，这个没限）。
// 不限 token 的回答（有人看着、本地主管 + 外部查询模型）里，主管一次能塞几万字给复核员。应该怎样：和 points 一样截短。
func TestReviewFirstR4UnresolvedIsBounded(t *testing.T) {
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message { return say(`{"ok": true}`) })
	rd := &reviewDesk{reviewer: ModelChoice{Name: "查询模型", Model: m}, question: "db01 慢吗", trace: NewTrace(nil)}
	_, _ = rd.check(context.Background(), []string{"db01 正常 [E1]"}, strings.Repeat("没查清", 20000))
	if n := len([]rune(m.lastInput("review"))); n > 10000 {
		t.Fatalf("复核员的输入有 %d 字，unresolved 没截短", n)
	}
}
