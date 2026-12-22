package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// failingTool 是自己出错的工具：how 决定是返回错误还是程序崩溃（panic）。
type failingTool struct{ how string }

func (t *failingTool) Info(context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: "query_metrics", Desc: "查指标"}, nil
}

func (t *failingTool) InvokableRun(context.Context, string, ...tool.Option) (string, error) {
	if t.how == "panic" {
		panic("index out of range")
	}
	return "", errors.New("failed to marshal output in json: unsupported value: NaN")
}

// 真遇到过：主管自己调的一个工具出错，整轮报错，三个子 Agent 跟着全停。
// 一个工具出错只算这一次没查成：告诉模型，其余照常，子 Agent 的报告照样收、答复照样写。
func TestToolFailureDoesNotEndTurn(t *testing.T) {
	for _, how := range []string{"error", "panic"} {
		for _, streaming := range []bool{false, true} {
			ht := newHostTool()
			m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
				if role != "main" {
					if n == 1 {
						return call(role, tc("query_metrics", `{"q":"a"}`), tc("check_host", `{"host":"db01"}`))
					}
					return say("db01 正常 [E1]。")
				}
				switch n {
				case 1:
					return call("m1", tc(NameDispatchAgent, `{"title":"查 db01","goal":"g","tools":["check_host","query_metrics"]}`), tc("query_metrics", `{"q":"b"}`))
				case 2:
					return call("m2", tc(NameWaitAgents, `{"seconds":10}`))
				}
				if !contentHas(input, "「查 db01」交了报告") {
					return say("没收到报告")
				}
				return say("数据库没有问题 [E1]。")
			})
			in := teamInput(m, ht, NewLive())
			in.Tools.Tools = append(in.Tools.Tools, &failingTool{how: how})
			res, err := NewRunner(nil, streaming).Run(context.Background(), in, (&sinkLog{}).sink)
			if err != nil {
				t.Errorf("%s：一个工具出错，整轮不该失败：%v", how, err)
				continue
			}
			if res.Answer != "数据库没有问题 [E1]。" || res.Partial {
				t.Errorf("%s：应照常收报告、写答复：%q", how, res.Answer)
			}
			if len(res.Steps) != 1 || res.Steps[0].Status != string(evidence.StatusError) || !strings.Contains(res.Steps[0].Summary, "没有查成") {
				t.Errorf("%s：页面的步骤里要看得出这次没查成：%+v", how, res.Steps)
			}
			if len(res.Agents) != 1 || res.Agents[0].Status != agentDone {
				t.Errorf("%s：子 Agent 里的工具出错也只算那一次：%+v", how, res.Agents)
			}
		}
	}
}

// slowTeam 是派出一个一直在查的子 Agent、主管第二步怎么走由 main 决定的一轮。
func slowTeam(t *testing.T, ctx context.Context, limits Limits, main func(n int) *schema.Message) (map[string]string, error) {
	t.Helper()
	m := newScript(func(role string, n int, _ []*schema.Message) *schema.Message {
		if role != "main" {
			return call(role, tc("slow_query", `{}`))
		}
		if n == 1 {
			return call("m1", tc(NameDispatchAgent, `{"title":"查 db01","goal":"g","tools":["slow_query"]}`))
		}
		return main(n)
	})
	in := teamInput(refusingModel{m}, newHostTool(), NewLive())
	in.Limits = limits
	in.Tools.Tools = append(in.Tools.Tools, &slowQueryTool{})
	log := &sinkLog{}
	_, err := NewRunner(nil, true).Run(ctx, in, log.sink)
	status := map[string]string{}
	for _, a := range log.activities() {
		if a.Type == "agent.report" {
			status["report"] = a.Title
		}
		if a.Type == "agent.dispatch" {
			status["dispatch"] = a.Status
		}
	}
	for _, n := range in.Trace.Nodes() {
		if n.Agent == "A1" && n.Kind == TraceAgent {
			status["error"], status["status"] = n.Error, n.Status
		}
		if n.Agent == MainAgent && n.Kind == TraceAgent {
			status["main"] = n.Status + " " + n.Error
		}
	}
	return status, err
}

// refusingModel 在剧本给 nil 时报错（Key 失效，不会重试）。
type refusingModel struct{ *scriptModel }

func (m refusingModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg := m.fn(roleOf(input), m.count(roleOf(input))+1, input)
	if msg == nil {
		return nil, errors.New("error, status code: 401, message: invalid api key")
	}
	return m.scriptModel.Stream(ctx, input, opts...)
}

func (m refusingModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

// slowQueryTool 一直查不完，直到被停掉。
type slowQueryTool struct{}

func (slowQueryTool) Info(context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: "slow_query", Desc: "慢查询"}, nil
}

func (slowQueryTool) InvokableRun(ctx context.Context, _ string, _ ...tool.Option) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// 整轮停下来时，还在查的子 Agent 是被停掉的，不是它自己出错；面板上要写清楚为什么停。
// 以前一律写“出错：这一轮已经停止（有人点了停止、到了上限或回答结束）”，用户以为是上限太小。
func TestStoppedSubAgentSaysWhy(t *testing.T) {
	check := func(name, main string, got map[string]string, want ...string) {
		t.Helper()
		if !strings.HasPrefix(got["main"], main) {
			t.Errorf("%s：主管自己的状态也要对，应为 %q：%q", name, main, got["main"])
		}
		if got["status"] != agentStopped || got["dispatch"] != agentStatusText[agentStopped] || got["report"] != "" {
			t.Errorf("%s：子 Agent 是被停掉的，不能写成它没查成：%v", name, got)
		}
		for _, w := range want {
			if !strings.Contains(got["error"], w) {
				t.Errorf("%s：原因里应有“%s”：%q", name, w, got["error"])
			}
		}
	}

	got, err := slowTeam(t, context.Background(), Limits{}, func(int) *schema.Message { return nil })
	if err == nil {
		t.Fatal("测试前提：主管这边要出错")
	}
	check("主管出错", agentError+" 模型的 API Key", got, "主管 Agent 出错", "API Key")

	ctx, cancel := context.WithCancelCause(context.Background())
	got, _ = slowTeam(t, ctx, Limits{}, func(int) *schema.Message {
		cancel(ErrStoppedByUser)
		return say("好")
	})
	check("有人点停止", agentStopped+" 有人点了停止", got, "点了停止")

	got, _ = slowTeam(t, context.Background(), Limits{MaxIterations: 2}, func(int) *schema.Message {
		return call("m2", tc("check_host", `{"host":"db01"}`))
	})
	check("到了步数上限", agentDone, got, "步数上限（2 轮）")
}
