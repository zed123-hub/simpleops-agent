package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// choiceRecorder 记下每次调用带的 tool_choice；reject 为 true 时像不支持指定工具的接口一样报错。
type choiceRecorder struct {
	calls  []string // 每次调用指定的工具，没指定是 ""
	reject bool
}

func (r *choiceRecorder) record(opts []model.Option) error {
	o := model.GetCommonOptions(&model.Options{}, opts...)
	name := ""
	if o.ToolChoice != nil && *o.ToolChoice == schema.ToolChoiceForced && len(o.AllowedToolNames) == 1 {
		name = o.AllowedToolNames[0]
	}
	r.calls = append(r.calls, name)
	if name != "" && r.reject {
		return errors.New("400 tool_choice is not supported")
	}
	return nil
}

func (r *choiceRecorder) Generate(_ context.Context, _ []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	if err := r.record(opts); err != nil {
		return nil, err
	}
	return schema.AssistantMessage("ok", nil), nil
}

func (r *choiceRecorder) Stream(_ context.Context, _ []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	if err := r.record(opts); err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{schema.AssistantMessage("ok", nil)}), nil
}

func (r *choiceRecorder) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return r, nil
}

func toolsOpt(names ...string) model.Option {
	var infos []*schema.ToolInfo
	for _, n := range names {
		infos = append(infos, &schema.ToolInfo{Name: n})
	}
	return model.WithTools(infos)
}

// 前几次调用依次强制指定的工具，本轮没有的工具跳过，用完以后照常由模型决定。
func TestForcedToolModelOrder(t *testing.T) {
	inner := &choiceRecorder{}
	m := newForcedToolModel(inner, []string{"search_knowledge", "missing_tool", "read_simpleops_docs"})
	opt := toolsOpt("search_knowledge", "read_simpleops_docs")
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := m.Generate(ctx, nil, opt); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"search_knowledge", "read_simpleops_docs", ""}
	for i := range want {
		if inner.calls[i] != want[i] {
			t.Fatalf("第 %d 次调用应该指定 %q：%v", i+1, want[i], inner.calls)
		}
	}
	if same := newForcedToolModel(inner, nil); same != model.ToolCallingChatModel(inner) {
		t.Fatal("没有要强制的工具时原样返回")
	}
}

// 接口不认 tool_choice 指定函数时，这次改成不指定再调一次，这一轮后面也不再指定，回答不失败。
func TestForcedToolModelFallsBack(t *testing.T) {
	inner := &choiceRecorder{reject: true}
	m := newForcedToolModel(inner, []string{"search_knowledge", "read_simpleops_docs"})
	opt := toolsOpt("search_knowledge", "read_simpleops_docs")
	ctx := context.Background()
	if _, err := m.Stream(ctx, nil, opt); err != nil {
		t.Fatalf("不支持时应该退回不指定：%v", err)
	}
	if _, err := m.Generate(ctx, nil, opt); err != nil {
		t.Fatal(err)
	}
	want := []string{"search_knowledge", "", ""}
	if len(inner.calls) != 3 || inner.calls[0] != want[0] || inner.calls[1] != "" || inner.calls[2] != "" {
		t.Fatalf("先试指定、失败后不再指定：%v", inner.calls)
	}
	// 停止（context 取消）不算接口不支持
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if shouldFallback(stopped, errors.New("canceled")) || shouldFallback(ctx, errTokenBudget) {
		t.Fatal("停止和 token 上限不应该退回重试")
	}
}
