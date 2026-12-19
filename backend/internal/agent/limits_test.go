package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// loopModel 是一个停不下来的假模型：每次都要求再调用一次 check_db，直到被上限拦下。
// 最后一条消息是“已经达到上限”的提示时，当作整理阶段性答复，回 partial（可以是空的，模拟思考吃满了输出）。
type loopModel struct {
	mu       sync.Mutex
	calls    int       // 要求调用工具的次数（不含整理阶段性答复）
	sameArgs bool      // true 时每次参数都一样（测重复调用检测）
	prompt   int       // 每次报告的输入 token
	partial  string    // 整理阶段性答复时写的正文
	finish   string    // 整理阶段性答复时报告的结束原因
	onCall   func(int) // 每次要求调用工具前调用（参数是第几次），用来在中途“关掉页面”
	inputs   [][]*schema.Message
	answered bool // 是否被要求整理过阶段性答复
	// answerMax 是整理阶段性答复那次调用限制的输出长度（没限制时为 0）
	answerMax int
}

func (m *loopModel) next(input []*schema.Message, opts []model.Option) *schema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inputs = append(m.inputs, input)
	usage := &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: m.prompt, CompletionTokens: 100, TotalTokens: m.prompt + 100}}
	if last := input[len(input)-1]; last.Role == schema.User && strings.Contains(last.Content, "已经达到") {
		m.answered = true
		if limit := model.GetCommonOptions(nil, opts...).MaxTokens; limit != nil {
			m.answerMax = *limit
		}
		msg := schema.AssistantMessage(m.partial, nil)
		usage.FinishReason = m.finish
		msg.ResponseMeta = usage
		return msg
	}
	m.calls++
	if m.onCall != nil {
		m.onCall(m.calls)
	}
	args := fmt.Sprintf(`{"round": %d}`, m.calls)
	if m.sameArgs {
		args = `{"db": "orders"}`
	}
	tc := schema.ToolCall{ID: fmt.Sprintf("c%d", m.calls), Function: schema.FunctionCall{Name: "check_db", Arguments: args}}
	msg := schema.AssistantMessage("", []schema.ToolCall{tc})
	msg.ResponseMeta = usage
	return msg
}

func (m *loopModel) Generate(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	return m.next(input, opts), nil
}

func (m *loopModel) Stream(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return schema.StreamReaderFromArray([]*schema.Message{m.next(input, opts)}), nil
}

func (m *loopModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) { return m, nil }

func loopInput(m *loopModel, et *echoTool, limits Limits, local bool) TurnInput {
	return TurnInput{
		Project:  &inventory.Project{ID: "demo", Name: "演示项目"},
		Env:      &inventory.Environment{ID: "dev", Name: "开发环境", Timezone: "Asia/Tokyo"},
		Scope:    inventory.Scope{ProjectID: "demo", Environment: "dev"},
		Question: "数据库现在有多少连接？",
		Tools:    &tools.Toolset{Tools: []tool.BaseTool{et}},
		Model:    ModelChoice{Name: "测试模型", Model: m, Local: local},
		Limits:   limits,
	}
}

// 网页回答有人看着时不限轮数；页面关掉（Unattended 返回 true）以后，轮数上限才生效，到了给阶段性答复。
func TestUnattendedLimitStartsWhenPageCloses(t *testing.T) {
	var closed atomic.Bool
	m := &loopModel{prompt: 500, partial: "目前有 8 个连接 [E1]。", onCall: func(n int) {
		if n == 6 {
			closed.Store(true) // 第 6 次调用以后页面关了
		}
	}}
	limits := Limits{MaxIterations: 3, MaxTokens: 1_000_000, Unattended: closed.Load}
	res, err := NewRunner(nil, true).Run(context.Background(), loopInput(m, &echoTool{}, limits, false), (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if m.calls != 6 {
		t.Fatalf("有人看着时应一直查下去，页面关掉后马上停：调用了 %d 次，应为 6", m.calls)
	}
	if !res.Partial || !strings.Contains(res.Answer, "步数上限（3 轮，页面关掉后没人看着时的上限）") || !strings.Contains(res.Answer, "目前有 8 个连接") {
		t.Fatalf("应给出注明原因的阶段性答复：%q", res.Answer)
	}
}

// 本地模型不限 token（只按轮数兜底），外部模型按 token 上限停下。
func TestLocalModelIgnoresTokenCap(t *testing.T) {
	limits := Limits{MaxIterations: 5, MaxTokens: 3000}

	external := &loopModel{prompt: 2000, partial: "到这里为止。"}
	res, err := NewRunner(nil, true).Run(context.Background(), loopInput(external, &echoTool{}, limits, false), (&sinkLog{}).sink)
	if err != nil || !res.Partial || !strings.Contains(res.Answer, "token 上限（3000）") {
		t.Fatalf("外部模型应按 token 上限停下：err=%v %q", err, res.Answer)
	}
	if external.calls >= 5 {
		t.Fatalf("外部模型应在轮数上限之前就因为 token 停下，调用了 %d 次", external.calls)
	}

	local := &loopModel{prompt: 2000, partial: "到这里为止。"}
	r := NewRunner(nil, true)
	r.SetLocalNotice(LocalNotice{Tokens: 5000})
	log := &sinkLog{}
	res, err = r.Run(context.Background(), loopInput(local, &echoTool{}, limits, true), log.sink)
	if err != nil || !res.Partial || !strings.Contains(res.Answer, "步数上限（5 轮）") {
		t.Fatalf("本地模型不限 token，应跑到轮数上限：err=%v %q", err, res.Answer)
	}
	if res.Usage.Total() <= 3000 {
		t.Fatalf("本地模型的用量应超过外部模型的 token 上限，实际 %d", res.Usage.Total())
	}
	// 过了提醒线（5000 token）只提醒一次，不打断。
	if log.count(event.TypeNotice) != 1 || !strings.Contains(res.Notice, "本地模型不限 token，没有因此中断") {
		t.Fatalf("本地模型过了提醒线应提醒一次：%d 次，%q", log.count(event.TypeNotice), res.Notice)
	}
}

// 外部模型、没过提醒线：不提醒。
func TestNoticeOnlyForLocalModels(t *testing.T) {
	if w := newNoticeWatch(LocalNotice{Tokens: 10}, false); w != nil {
		t.Fatal("外部模型不该有提醒器")
	}
	w := newNoticeWatch(LocalNotice{After: time.Hour, Tokens: 1000}, true)
	log := &sinkLog{}
	w.check(Usage{InputTokens: 400, OutputTokens: 100}, log.sink)
	if w.result() != "" || log.count(event.TypeNotice) != 0 {
		t.Fatal("没过提醒线不该提醒")
	}
	w.check(Usage{InputTokens: 900, OutputTokens: 200}, log.sink)
	w.check(Usage{InputTokens: 2000, OutputTokens: 200}, log.sink)
	if log.count(event.TypeNotice) != 1 || !strings.Contains(w.result(), "60 分钟或 1000 token") {
		t.Fatalf("过线后只提醒一次：%d 次，%q", log.count(event.TypeNotice), w.result())
	}
}

// 到了上限，整理阶段性答复时模型思考吃满了输出、正文是空的：不报错，改为直接列出已经查到的结果。
func TestStagedAnswerFallsBackWhenEmpty(t *testing.T) {
	m := &loopModel{prompt: 500, partial: "", finish: "length"}
	res, err := NewRunner(nil, true).Run(context.Background(), loopInput(m, &echoTool{}, Limits{MaxIterations: 2}, false), (&sinkLog{}).sink)
	if err != nil {
		t.Fatalf("阶段性答复为空不该让整轮失败：%v", err)
	}
	if !m.answered || !res.Partial {
		t.Fatalf("应先让模型整理阶段性答复：answered=%v partial=%v", m.answered, res.Partial)
	}
	for _, want := range []string{PartialPrefix, "模型没能整理出答复（模型没有给出答复（结束原因 length））", "连接 8 个 [E1]"} {
		if !strings.Contains(res.Answer, want) {
			t.Fatalf("答复里应有 %q：%q", want, res.Answer)
		}
	}
}

// 按 token 上限停下时，要给最后整理阶段性答复留够输出：正文加思考余量。
// rc.8 只留 1000，真到顶时只剩一两千可写，思考型模型想一会儿就写满了，正文是空的（12-19 重新调查，结束原因 length）。
func TestTokenBudgetLeavesRoomForStagedAnswer(t *testing.T) {
	m := &loopModel{prompt: 20000, partial: "目前有 8 个连接 [E1]。"}
	res, err := NewRunner(nil, true).Run(context.Background(), loopInput(m, &echoTool{}, Limits{MaxTokens: 150_000}, false), (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if !m.answered || !res.Partial || !strings.Contains(res.Answer, "目前有 8 个连接") {
		t.Fatalf("到了 token 上限应让模型整理阶段性答复：answered=%v partial=%v answer=%q", m.answered, res.Partial, res.Answer)
	}
	if want := maxAnswerOutput + answerThinkingRoom; m.answerMax != want {
		t.Fatalf("整理阶段性答复应能写 %d（正文 + 思考余量），实际限制为 %d", want, m.answerMax)
	}
	if total := res.Usage.Total(); total > 150_000 {
		t.Fatalf("累计用量不能超过上限：%d", total)
	}
}

// 程序直接列结果时，每条写成“标题（工具）：一行摘要”，摘要过长就截断。
func TestListedAnswerIsReadable(t *testing.T) {
	long := strings.Repeat("apiVersion: v1\nkind: Pod\n", 40)
	records := []toolRecord{
		{label: "查询 Prometheus", arguments: `{"promql":"up","title":"当前最近5分钟规则组漏评次数"}`,
			content: `{"evidence_ids":["E1"],"status":"ok","summary":"{rule_group=\"a\"} = 0；{rule_group=\"b\"} = 0"}`},
		{label: "Kubernetes：pods_get", arguments: `{"name":"prometheus-kps-0"}`,
			content: fmt.Sprintf(`{"evidence_ids":["E2"],"status":"ok","summary":%q}`, long)},
	}
	text := listedAnswer("模型没能整理出答复", records)
	if !strings.Contains(text, "- 当前最近5分钟规则组漏评次数（查询 Prometheus）：{rule_group=\"a\"} = 0；{rule_group=\"b\"} = 0 [E1]") {
		t.Fatalf("应以模型起的标题开头：%s", text)
	}
	line := text[strings.Index(text, "- Kubernetes"):]
	line = line[:strings.Index(line, "\n")]
	if strings.Contains(line, "\\n") || len([]rune(line)) > listedSummaryRunes+60 || !strings.HasSuffix(line, "[E2]") {
		t.Fatalf("长摘要应压成一行并截断，后面照常带编号：%q", line)
	}
}

// 同一个工具、同样的参数连续调用：前两次照常执行，第 3 次起不执行，换成提醒交给模型（不中断回答）。
func TestRepeatedCallsAreNotExecuted(t *testing.T) {
	m := &loopModel{prompt: 500, sameArgs: true, partial: "连接 8 个 [E1]。"}
	et := &echoTool{}
	res, err := NewRunner(nil, true).Run(context.Background(), loopInput(m, et, Limits{MaxIterations: 5}, false), (&sinkLog{}).sink)
	if err != nil || !res.Partial {
		t.Fatalf("应跑到轮数上限给阶段性答复：err=%v", err)
	}
	if et.calls != 2 {
		t.Fatalf("连续相同的调用只应执行 2 次，实际 %d 次", et.calls)
	}
	// 第 4 次调用模型时，最后一条工具结果是第 3 次没执行的提醒。
	last := m.inputs[3][len(m.inputs[3])-1]
	if last.Role != schema.Tool || !strings.Contains(last.Content, "没有再执行") || !strings.Contains(last.Content, "换个思路") {
		t.Fatalf("第 3 次相同调用应换成提醒：%q", last.Content)
	}
	var denied int
	for _, s := range res.Steps {
		if s.Status == "denied" {
			denied++
		}
	}
	if denied != 3 {
		t.Fatalf("第 3、4、5 次相同调用在步骤里应记为已拒绝执行，实际 %d 个", denied)
	}
}

// 参数只是键的顺序、空白不同也算同样的调用；换了参数或换了工具重新数。
func TestRepeatGuardCountsConsecutive(t *testing.T) {
	g := &repeatGuard{}
	steps := []struct {
		name, args string
		want       int
	}{
		{"query", `{"a":1,"b":2}`, 1},
		{"query", `{ "b": 2, "a": 1 }`, 2},
		{"query", `{"a":1,"b":2}`, 3},
		{"query", `{"a":1,"b":3}`, 1},
		{"other", `{"a":1,"b":3}`, 1},
		{"other", `{"a":1,"b":3}`, 2},
	}
	for i, s := range steps {
		if got := g.observe(s.name, s.args); got != s.want {
			t.Fatalf("第 %d 次：应为连续第 %d 次，得到 %d", i+1, s.want, got)
		}
	}
}
