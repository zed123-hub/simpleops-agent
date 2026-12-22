package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// linesModel 按剧本一次一条地输出，记下每次收到的消息。
type linesModel struct {
	script []*schema.Message
	inputs [][]*schema.Message
}

func (m *linesModel) Generate(_ context.Context, input []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	m.inputs = append(m.inputs, input)
	return m.script[min(len(m.inputs), len(m.script))-1], nil
}

func (m *linesModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, _ := m.Generate(ctx, input, opts...)
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

func (m *linesModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) { return m, nil }

func callMessage(id, name, args string) *schema.Message {
	return schema.AssistantMessage("", []schema.ToolCall{{ID: id, Type: "function", Function: schema.FunctionCall{Name: name, Arguments: args}}})
}

func linesInput(m model.ToolCallingChatModel, list ...tool.BaseTool) TurnInput {
	in := loopInput(nil, &echoTool{}, Limits{}, false)
	in.Model = ModelChoice{Name: "测试模型", Model: m}
	in.Tools.Tools = list
	return in
}

// 模型写了不存在的工具名、写坏了参数：当作这次调用的结果告诉它，整轮不中断，后面照常查、照常答。
func TestWrongToolCallDoesNotEndTurn(t *testing.T) {
	m := &linesModel{script: []*schema.Message{
		callMessage("c1", "db_check", `{}`),       // 没有这个工具
		callMessage("c2", "check_db", `{"db": "`), // 参数没写完整
		callMessage("c3", "check_db", ``),         // 没写参数
		schema.AssistantMessage("现在有 8 个连接 [E1]。", nil),
	}}
	et := &echoTool{}
	res, err := NewRunner(nil, true).Run(context.Background(), linesInput(m, et), (&sinkLog{}).sink)
	if err != nil {
		t.Fatalf("模型调错工具时整轮不应该失败：%v", err)
	}
	if res.Answer != "现在有 8 个连接 [E1]。" || len(res.Steps) != 3 {
		t.Fatalf("应该照常查完再答：%+v", res)
	}
	if res.Steps[0].Status != string(evidence.StatusDenied) || !strings.Contains(res.Steps[0].Summary, "没有 db_check 这个工具") {
		t.Fatalf("步骤里要看得出工具名写错了：%+v", res.Steps[0])
	}
	told := m.inputs[1][len(m.inputs[1])-1]
	if told.Role != schema.Tool || !strings.Contains(told.Content, `"available":["check_db"]`) {
		t.Fatalf("要告诉模型能用哪些工具：%+v", told)
	}
	// 写坏的参数不再原样发回去：不少服务解析不了历史里的参数会拒绝整个请求
	for _, msg := range m.inputs[3] {
		for _, call := range msg.ToolCalls {
			if !validArguments(call.Function.Arguments) {
				t.Fatalf("历史里还有写坏的参数：%q", call.Function.Arguments)
			}
		}
	}
	if m.script[1].ToolCalls[0].Function.Arguments != `{"db": "` {
		t.Fatal("不能改原来的消息")
	}
}

func TestSimilarToolNamesFirst(t *testing.T) {
	got := similarFirst([]string{"run_command", "query_logs", "query_prometheus"}, "prometheus_query")
	if strings.Join(got, ",") != "query_prometheus,query_logs,run_command" {
		t.Fatalf("名字像的要排前面：%v", got)
	}
}
