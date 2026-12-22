package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// phaseModel 是测“按阶段选模型”的假模型：前 steps 次调用要求调用 check_db，之后写答复 text。
// 每次报告输入 prompt、输出 out；流式时用量放在最后一块（和多数厂商一样）。fail 不为空时每次都报这个错。
type phaseModel struct {
	mu     sync.Mutex
	steps  int
	text   string
	prompt int
	out    int
	fail   error
	calls  int
	// answerSteps 记下每次调用时 context 里有没有“写结论”标记
	answerSteps []bool
}

func (m *phaseModel) next(ctx context.Context) (*schema.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	answer, _ := ctx.Value(answerStepKey{}).(bool)
	m.answerSteps = append(m.answerSteps, answer)
	if m.fail != nil {
		return nil, m.fail
	}
	var msg *schema.Message
	if m.calls <= m.steps {
		tc := schema.ToolCall{ID: fmt.Sprintf("q%d", m.calls), Function: schema.FunctionCall{Name: "check_db", Arguments: fmt.Sprintf(`{"round":%d}`, m.calls)}}
		msg = schema.AssistantMessage("", []schema.ToolCall{tc})
	} else {
		msg = schema.AssistantMessage(m.text, nil)
	}
	msg.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: m.prompt, CompletionTokens: m.out, TotalTokens: m.prompt + m.out}}
	return msg, nil
}

func (m *phaseModel) Generate(ctx context.Context, _ []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	return m.next(ctx)
}

func (m *phaseModel) Stream(ctx context.Context, _ []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.next(ctx)
	if err != nil {
		return nil, err
	}
	meta := msg.ResponseMeta
	msg.ResponseMeta = nil
	// 拆成几块：工具调用 / 正文一块，用量单独一块
	return schema.StreamReaderFromArray([]*schema.Message{msg, {Role: schema.Assistant, ResponseMeta: meta}}), nil
}

func (m *phaseModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) { return m, nil }

func phaseInput(query, answer *phaseModel, et *echoTool, limits Limits, queryLocal bool) TurnInput {
	return TurnInput{
		Project:    &inventory.Project{ID: "demo", Name: "演示项目"},
		Env:        &inventory.Environment{ID: "dev", Name: "开发环境", Timezone: "Asia/Tokyo"},
		Scope:      inventory.Scope{ProjectID: "demo", Environment: "dev"},
		Question:   "数据库现在有多少连接？",
		Tools:      &tools.Toolset{Tools: []tool.BaseTool{et}},
		Model:      ModelChoice{ID: 1, Name: "强模型", Model: answer},
		QueryModel: ModelChoice{ID: 2, Name: "查询模型", Model: query, Local: queryLocal},
		Limits:     limits,
	}
}

// 设了查询模型：查的每一步用查询模型，它要写答复时那份不用，改由强模型写结论；
// 用量里查询模型的部分（含没用上的那份答复）单独记，强模型只记写结论那一次。流式、非流式都一样。
func TestPhasedModelQueriesThenAnswers(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		for _, limits := range []Limits{{}, {MaxTokens: 300_000}} {
			query := &phaseModel{steps: 2, text: "查询模型的答复", prompt: 1000, out: 50}
			answer := &phaseModel{text: "强模型的结论：连接 8 个 [E1]", prompt: 1200, out: 300}
			et := &echoTool{}
			res, err := NewRunner(nil, streaming).Run(context.Background(), phaseInput(query, answer, et, limits, false), (&sinkLog{}).sink)
			if err != nil {
				t.Fatalf("streaming=%v limits=%v：%v", streaming, limits, err)
			}
			if !strings.Contains(res.Answer, "强模型的结论") || strings.Contains(res.Answer, "查询模型的答复") {
				t.Fatalf("streaming=%v：结论应由强模型写，得到 %q", streaming, res.Answer)
			}
			if et.calls != 2 || query.calls != 3 || answer.calls != 1 {
				t.Fatalf("streaming=%v：工具 %d 次（应 2）、查询模型 %d 次（应 3）、强模型 %d 次（应 1）",
					streaming, et.calls, query.calls, answer.calls)
			}
			if !answer.answerSteps[0] {
				t.Fatalf("streaming=%v：强模型写结论那次应带“写结论”标记（预算按结论检查）", streaming)
			}
			u := res.Usage
			if u.Calls != 4 || u.Query.Calls != 3 {
				t.Fatalf("streaming=%v：调用应共 4 次、查询模型 3 次：%+v", streaming, u)
			}
			if u.Query.InputTokens != 3000 || u.Query.OutputTokens != 150 {
				t.Fatalf("streaming=%v：查询模型用量应为 3000/150：%+v", streaming, u.Query)
			}
			if a := u.Answer(); a.Calls != 1 || a.InputTokens != 1200 || a.OutputTokens != 300 {
				t.Fatalf("streaming=%v：强模型用量应为 1 次 1200/300：%+v", streaming, a)
			}
			if res.QueryModel.Name != "查询模型" {
				t.Fatalf("结果里应带上查询模型：%+v", res.QueryModel)
			}
		}
	}
}

// 查询模型出错（连不上、不认参数等）：这一步改由强模型做，回答照常完成，不算进查询模型的用量。
func TestPhasedModelFallsBackOnQueryError(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		query := &phaseModel{fail: errors.New("dial tcp: connection refused")}
		answer := &phaseModel{steps: 1, text: "强模型的结论 [E1]", prompt: 1000, out: 100}
		res, err := NewRunner(nil, streaming).Run(context.Background(), phaseInput(query, answer, &echoTool{}, Limits{}, false), (&sinkLog{}).sink)
		if err != nil {
			t.Fatalf("streaming=%v：查询模型出错不该让整轮失败：%v", streaming, err)
		}
		if !strings.Contains(res.Answer, "强模型的结论") {
			t.Fatalf("streaming=%v：得到 %q", streaming, res.Answer)
		}
		if res.Usage.Query.Calls != 0 || res.Usage.Calls != 2 {
			t.Fatalf("streaming=%v：用量应全记在强模型名下：%+v", streaming, res.Usage)
		}
	}
	// 停止、到了上限的错误照常返回，不换模型重试
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if fallBack(ctx, errors.New("x")) || fallBack(context.Background(), errTokenBudget) || fallBack(context.Background(), errCallBudget) {
		t.Fatal("停止、到上限时不该换模型")
	}
}

// 本地的查询模型不按 token 收钱：它的用量不算进 token 上限，上限只管强模型。
func TestLocalQueryModelIsFree(t *testing.T) {
	// 查询模型每次报告 1.5 万输入：要是算进上限，3 万的上限查一步就到顶了（中间步骤要放得下“这一次 + 下一步 + 结论”）
	query := &phaseModel{steps: 3, text: "查询模型的答复", prompt: 15000, out: 50}
	answer := &phaseModel{text: "强模型的结论 [E1]", prompt: 5000, out: 300}
	limits := Limits{MaxTokens: 30000}
	res, err := NewRunner(nil, true).Run(context.Background(), phaseInput(query, answer, &echoTool{}, limits, true), (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Answer, "强模型的结论") || res.Partial {
		t.Fatalf("本地查询模型不该占上限，应查完由强模型写结论：partial=%v %q", res.Partial, res.Answer)
	}
	if query.calls != 4 {
		t.Fatalf("查询模型应调用 4 次（3 步查询 + 1 份没用上的答复），实际 %d", query.calls)
	}
}

// 写结论那一次只要放得下它自己的输入和结论，不像中间步骤那样再为下一步预留。
func TestBeforeAnswerOnlyNeedsRoomForAnswer(t *testing.T) {
	input := []*schema.Message{schema.UserMessage(strings.Repeat("连接数的查询结果", 400))}
	g := newBudgetGuard(30000)
	est := g.EstimateInput(input)
	if est < 1000 || est > 5000 {
		t.Fatalf("测试数据的估算量不合适：%d", est)
	}
	g.calls, g.used = 1, 30000-est-reserveAnswerOutput // 中间步骤放不下“这一次 + 下一步 + 结论”
	if _, err := g.before(input, 0); !errors.Is(err, errTokenBudget) {
		t.Fatalf("中间步骤应被拦下：%v", err)
	}
	limit, err := g.beforeAnswer(input, 0)
	if err != nil {
		t.Fatalf("写结论应放行：%v", err)
	}
	if limit != reserveAnswerOutput {
		t.Fatalf("输出应限制在剩下的额度 %d，得到 %d", reserveAnswerOutput, limit)
	}
	if g.calls != 1 {
		t.Fatalf("写结论替的是刚才那一步，不再数调用次数：%d", g.calls)
	}
	g.used = 30000 - est - minAnswerOutput + 1
	if _, err := g.beforeAnswer(input, 0); !errors.Is(err, errTokenBudget) {
		t.Fatalf("连最短的结论都放不下时应拦下：%v", err)
	}
}

// 没设查询模型时原样返回强模型；WithTools 换出来的模型和原来的共用“没用上的答复”的用量。
func TestNewPhasedModel(t *testing.T) {
	answer := &phaseModel{}
	if newPhasedModel(nil, answer) != model.ToolCallingChatModel(answer) {
		t.Fatal("没设查询模型时应原样返回")
	}
	m := newPhasedModel(&phaseModel{text: "x", prompt: 10, out: 1}, answer).(*phasedModel)
	other, err := m.WithTools(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Generate(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if u := m.discardedUsage(); u.Query.Calls != 1 || u.Query.InputTokens != 10 {
		t.Fatalf("换出来的模型的用量应记在同一处：%+v", u)
	}
}
