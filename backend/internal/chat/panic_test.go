package chat

import (
	"context"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
)

// panicModel 模拟模型适配里的程序错误：一调用就 panic。
type panicModel struct{}

func (panicModel) WithTools(_ []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return panicModel{}, nil
}

func (panicModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	panic("模型适配出错")
}

func (panicModel) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	panic("模型适配出错")
}

// 回答里出了 panic：这一轮记为出错并保存答复，服务不退出，同一会话还能接着问。
func TestPanicInTurnOnlyFailsThatTurn(t *testing.T) {
	env := newTestEnv(t, false)
	env.service.runner = agent.NewRunner(agent.FixedModel(panicModel{}, "demo"), false)
	ctx := context.Background()
	conv, err := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	if err != nil {
		t.Fatal(err)
	}
	reply, err := env.service.Ask(ctx, env.actor, conv.ID, "你好", (&eventLog{}).sink)
	if reply == nil || !strings.Contains(reply.Error, "内部出错") {
		t.Fatalf("panic 应变成这一轮的错误，得到 reply=%+v err=%v", reply, err)
	}

	env.service.runner = agent.NewRunner(agent.FixedModel(agent.NewDemoModel(), "demo"), false)
	reply, err = env.service.Ask(ctx, env.actor, conv.ID, "再问一次", (&eventLog{}).sink)
	if err != nil || reply == nil || reply.Error != "" {
		t.Fatalf("出错之后同一会话应能接着问，得到 reply=%+v err=%v", reply, err)
	}
}
