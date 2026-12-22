package agent

// 独立交叉审查（rc.18 的 21 条修复）写的反例测试：修好之前全部失败。T3 按改法重写过，另外补了 TestWrongToolStopKeepsResults。

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

func endedWith(text, reason string) *schema.Message {
	m := schema.AssistantMessage(text, nil)
	m.ResponseMeta = &schema.ResponseMeta{FinishReason: reason, Usage: &schema.TokenUsage{PromptTokens: 1000, CompletionTokens: 100, TotalTokens: 1100}}
	return m
}

// T1：只思考、没写正文、停在输出长度上限；另外整理的阶段性答复是写完的，不该再标“没写完”（页面会多出“接着写”按钮）。
func TestCrossReviewT1SilenceNotMarkedTruncated(t *testing.T) {
	m := &linesModel{script: []*schema.Message{
		callMessage("c1", "check_db", `{"n":1}`),
		endedWith("", "length"),
		endedWith("现在有 8 个连接 [E1]。", "stop"),
	}}
	res, err := NewRunner(nil, true).Run(context.Background(), linesInput(m, &echoTool{}), (&sinkLog{}).sink)
	if err != nil || !strings.Contains(res.Answer, "现在有 8 个连接") {
		t.Fatalf("测试前提：应整理出答复：%v %+v", err, res)
	}
	if res.Truncated {
		t.Error("整理出来的答复是写完的，却标了 Truncated，页面会显示“没写完，接着写”")
	}
}

// T2：先写的答复停在长度上限，等子 Agent 时到点，重新整理出来的答复是写完的，不该还带着旧答复的“没写完”。
func TestCrossReviewT2TimeUpClearsTruncated(t *testing.T) {
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if role == "A1" {
			if n == 1 {
				return call("a1", tc("check_host", `{"host":"db01"}`))
			}
			time.Sleep(600 * time.Millisecond)
			return say("db01 磁盘 80%。")
		}
		switch n {
		case 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"查 db01","goal":"看 db01"}`))
		case 2:
			return endedWith("先写的答复写到一半", "length")
		}
		return endedWith("整理后的答复：db01 正常 [E1]。", "stop")
	})
	m.chunked = true
	ctx, cancel := WithTimeLimit(context.Background(), 600*time.Millisecond, false)
	defer cancel()
	res, err := NewRunner(nil, true).Run(ctx, teamInput(m, newHostTool(), NewLive()), (&sinkLog{}).sink)
	if err != nil || !strings.Contains(res.Answer, "整理后的答复") {
		t.Fatalf("测试前提：应按查到的重新整理：%v %+v", err, res)
	}
	if res.Truncated {
		t.Error("重新整理的答复是写完的，还带着旧答复的“没写完”")
	}
}

// meterModel 按输入的实际大小算账（和 sizeModel 同一算法），流被掐断的那次照样算：输入 + 已经吐出来的字。
// fn 返回输出、想写多少 token、是不是一直想到被掐断。
type meterModel struct {
	mu     sync.Mutex
	calls  map[string]int
	used   int            // 厂商会计费的总量
	broken map[string]int // 每个角色被掐断的调用一共多少
	inputs map[string][]int
	fn     func(role string, n int, input []*schema.Message) (*schema.Message, int, bool)
}

func newMeter(fn func(role string, n int, input []*schema.Message) (*schema.Message, int, bool)) *meterModel {
	return &meterModel{calls: map[string]int{}, broken: map[string]int{}, inputs: map[string][]int{}, fn: fn}
}

func (m *meterModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) { return m, nil }

func (m *meterModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	panic("测试只用流式")
}

func (m *meterModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	role := roleOf(input)
	options := model.GetCommonOptions(&model.Options{}, opts...)
	prompt := estimateMessages(input) + estimateTools(options.Tools)
	m.mu.Lock()
	m.calls[role]++
	n := m.calls[role]
	m.inputs[role] = append(m.inputs[role], prompt)
	m.mu.Unlock()
	msg, want, hang := m.fn(role, n, input)
	if !hang {
		out, finish := want, "stop"
		if options.MaxTokens != nil && out > *options.MaxTokens {
			out, finish = *options.MaxTokens, "length"
		}
		msg.ResponseMeta = &schema.ResponseMeta{FinishReason: finish, Usage: &schema.TokenUsage{PromptTokens: prompt, CompletionTokens: out, TotalTokens: prompt + out}}
		m.mu.Lock()
		m.used += prompt + out
		m.mu.Unlock()
		return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
	}
	sr, sw := schema.Pipe[*schema.Message](1)
	go func() {
		defer sw.Close()
		<-ctx.Done()
		m.mu.Lock()
		m.used += prompt
		m.broken[role] += prompt
		m.mu.Unlock()
		sw.Send(nil, ctx.Err())
	}()
	return sr, nil
}

func meterInput(m model.ToolCallingChatModel, maxTokens, size int) TurnInput {
	in := teamInput(m, newHostTool(), NewLive())
	rec := evidence.NewRecorder()
	in.Recorder = rec
	in.Tools = &tools.Toolset{Tools: []tool.BaseTool{&bigTool{recorder: rec, size: size}}}
	in.Limits = Limits{MaxIterations: 20, MaxTokens: maxTokens}
	return in
}

// T3：到点掐断主管的那次也要算进 token 上限（guard）。整理答复时用量取 result.Usage 和 guard 里大的：
// 子 Agent 的用量只在 guard 里，掐断的那次以前只在 result.Usage 里，各漏一块，以为还剩很多。
func TestCrossReviewT3TimeUpCountsBothSides(t *testing.T) {
	const limit, mainDone, subs = 130_000, 20_000, 80_000
	m := newMeter(func(_ string, n int, _ []*schema.Message) (*schema.Message, int, bool) {
		if n == 1 {
			return nil, 0, true // 一直想到被掐断
		}
		return say("整理好的答复。"), 20000, false
	})
	guard := newBudgetGuard(limit)
	guard.used = mainDone + subs          // 主管读完的调用 + release 还回来的子 Agent 用量
	usage := Usage{InputTokens: mainDone} // 主管读完的调用
	long := strings.Repeat("磁", 15000)    // 掐断的那次输入约 1.5 万
	input := []*schema.Message{schema.UserMessage(long)}
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := (&budgetModel{inner: m, guard: guard}).Stream(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	for err == nil {
		_, err = stream.Recv()
	}
	usage.addBroken(context.Background(), "", input, nil, nil, false)
	broken := m.used
	near := func(got int) bool { return got >= broken && got < broken+100 } // 两边都是估的，差几个字
	if got := guard.Used() - mainDone - subs; broken < 15000 || !near(got) || !near(usage.Total()-mainDone) {
		t.Fatalf("掐断的那次用了 %d，两边都要记上：上限那边 %d，用量页 %d", broken, got, usage.Total()-mainDone)
	}

	var records []toolRecord
	for range 8 {
		records = append(records, toolRecord{label: "查询", arguments: "{}", content: strings.Repeat("磁", 3000)})
	}
	_, err = NewRunner(nil, true).answerFromRecords(context.Background(), m, "你是 SimpleOps", []*schema.Message{schema.UserMessage("db01 为什么慢？")},
		records, 0, "> 说明\n\n", "已经达到时长上限", (&sinkLog{}).sink, &usage, guard)
	if err != nil {
		t.Fatal(err)
	}
	if total := mainDone + subs + m.used; total > limit {
		t.Errorf("整轮用量 %d 超过上限 %d（超 %d）", total, limit, total-limit)
	}
}

// T3b：到点时子 Agent 正在调用模型，这一次厂商照样计费，但哪边都没记（用量页比账单少，token 上限也少算）。
func TestCrossReviewT3StoppedSubAgentCallIsCounted(t *testing.T) {
	m := newMeter(func(role string, n int, input []*schema.Message) (*schema.Message, int, bool) {
		if role == "A1" {
			if n == 1 {
				return call("a1", tc("check_host", `{"host":"h1"}`)), 100, false
			}
			return nil, 0, true
		}
		switch {
		case n == 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"查 h1","goal":"看 h1"}`)), 100, false
		case contentHas(input[len(input)-1:], "不能再调用任何工具"):
			return say("整理好的答复 [E1]。"), 200, false
		}
		return call("m"+string(rune('0'+n)), tc(NameWaitAgents, `{"seconds":5}`)), 100, false
	})
	ctx, cancel := WithTimeLimit(context.Background(), 1500*time.Millisecond, false)
	defer cancel()
	res, err := NewRunner(nil, true).Run(ctx, meterInput(m, 0, 12000), (&sinkLog{}).sink)
	if err != nil || m.broken["A1"] == 0 {
		t.Fatalf("测试前提：子 Agent 应在调用模型时被停：%v %+v", err, m.broken)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t.Logf("实际 %d，记了 %d，少记 %d（子 Agent 被停的那次 %d）", m.used, res.Usage.Total(), m.used-res.Usage.Total(), m.broken["A1"])
	if m.used-res.Usage.Total() > 1000 {
		t.Errorf("子 Agent 被停的那次调用 %d token 没有记进用量", m.broken["A1"])
	}
}

// halfWriter 整理阶段性答复时写了很长一段，然后一直不结束（等到彻底超时）。
type halfWriter struct{ linesModel }

func (m *halfWriter) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) { return m, nil }

func (m *halfWriter) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	if !contentHas(input[len(input)-1:], "不能再调用任何工具") {
		return m.linesModel.Stream(ctx, input, opts...)
	}
	sr, sw := schema.Pipe[*schema.Message](1)
	go func() {
		defer sw.Close()
		sw.Send(schema.AssistantMessage("【异常】db01 连接数打满 [E1]。"+strings.Repeat("字", 400), nil), nil)
		<-ctx.Done()
		sw.Send(nil, ctx.Err())
	}()
	return sr, nil
}

// T4：整理阶段性答复写到一半、宽限时间也用完了：说明里写“掐断时已经写出来的留着”，实际清掉换成了结果列表。
func TestCrossReviewT4KeepsHalfWrittenPartial(t *testing.T) {
	m := &halfWriter{linesModel{script: []*schema.Message{callMessage("c1", "check_db", `{"n":1}`), callMessage("c2", "check_db", `{"n":2}`)}}}
	start := time.Now()
	parent := context.WithValue(context.Background(), timeLimitKey{}, timeLimit{limit: 400 * time.Millisecond, stopAt: start.Add(200 * time.Millisecond)})
	ctx, cancel := context.WithTimeout(parent, time.Second) // 相当于 limit + answerGrace
	defer cancel()
	log := &sinkLog{}
	res, err := NewRunner(nil, true).Run(ctx, linesInput(m, &slowTool{}), log.sink)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Answer, "db01 连接数打满") {
		t.Errorf("已经写出来的 400 多字结论被清掉了，换成：%s", truncateRunes(res.Answer, 160))
	}
	if !strings.HasPrefix(res.Answer, PartialPrefix) || !strings.HasSuffix(res.Answer, timeUpNote) || !res.Partial {
		t.Errorf("要写明是阶段性答复、后面没写完：%s", res.Answer)
	}
	if text, _, _ := answerText(log); text != res.Answer {
		t.Errorf("页面上看到的要和存下来的一样：%s", text)
	}
}

// T6：有人看着的网页回答不限轮数。模型一直叫同一个不存在的工具（参数也一样）：以前第一次就整轮报错停下，
// 现在每次都回一句提示、一直转下去，每一步都花 token。应该怎样：连着错几次就停下来，说明原因。
func TestCrossReviewT6WrongToolForeverStops(t *testing.T) {
	m := &linesModel{script: []*schema.Message{callMessage("c1", "db_check", `{"n":1}`)}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := NewRunner(nil, true).Run(ctx, linesInput(m, &echoTool{}), (&sinkLog{}).sink)
	if len(m.inputs) != maxWrongRounds || err == nil || !strings.Contains(err.Error(), "没叫对工具（最后一次叫的是 db_check）") {
		t.Errorf("一直叫同一个不存在的工具，应 %d 次就停并说明原因：调用了 %d 次，%v", maxWrongRounds, len(m.inputs), err)
	}
}

// 之前查到过东西的，停下时照样给阶段性答复；中间叫对过一次就重新数；没写参数不算叫错。
func TestWrongToolStopKeepsResults(t *testing.T) {
	wrong, bad := callMessage("w", "db_check", `{}`), callMessage("b", "check_db", `{"n": `)
	m := &linesModel{script: []*schema.Message{
		wrong, wrong, wrong, callMessage("c1", "check_db", ``), wrong, bad, wrong, bad, wrong,
		schema.AssistantMessage("现在有 8 个连接 [E1]。", nil),
	}}
	res, err := NewRunner(nil, true).Run(context.Background(), linesInput(m, &echoTool{}), (&sinkLog{}).sink)
	if err != nil || !res.Partial || !strings.HasPrefix(res.Answer, PartialPrefix+"连续叫错工具的上限（5 次）") ||
		!strings.Contains(res.Answer, "现在有 8 个连接 [E1]。") || len(m.inputs) != 10 {
		t.Fatalf("应按查到的整理：%v %+v 调用 %d 次", err, res, len(m.inputs))
	}
}

// 查询模型正在想、还没定下来是调工具还是写答复时被掐断：这次也记进用量，并且记在查询模型名下。
func TestBrokenQueryModelCallIsCounted(t *testing.T) {
	query := newMeter(func(string, int, []*schema.Message) (*schema.Message, int, bool) { return nil, 0, true })
	guard := newBudgetGuard(100_000)
	m := newPhasedModel(&budgetModel{inner: query, guard: guard}, &phaseModel{}).(*phasedModel)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := m.Stream(ctx, []*schema.Message{schema.UserMessage(strings.Repeat("磁", 5000))}); err == nil {
		t.Fatal("测试前提：应被掐断")
	}
	u := m.discardedUsage()
	if u.Query.Calls != 1 || u.Query.InputTokens < 5000 || u.EstimatedTokens != u.Query.EstimatedTokens || u.Answer().Total() != 0 || u.Answer().EstimatedTokens != 0 {
		t.Fatalf("应记在查询模型名下，标成估算的：%+v", u)
	}
	if guard.Used() != u.Total() {
		t.Fatalf("token 上限那边也要算上：%d，用量 %d", guard.Used(), u.Total())
	}
}
