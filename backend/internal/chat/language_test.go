package chat

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
)

// promptRecorder 包着演示模型，记下每次收到的系统提示词，用来核对答复语言的要求有没有带到模型。
type promptRecorder struct {
	inner *agent.DemoModel
	mu    sync.Mutex
	last  string
}

func (r *promptRecorder) record(input []*schema.Message) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(input) > 0 && input[0].Role == schema.System {
		r.last = input[0].Content
	}
}

func (r *promptRecorder) system() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last
}

func (r *promptRecorder) WithTools(_ []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return r, nil
}

func (r *promptRecorder) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	r.record(input)
	return r.inner.Generate(ctx, input, opts...)
}

func (r *promptRecorder) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	r.record(input)
	return r.inner.Stream(ctx, input, opts...)
}

// 答复语言：有人提问时跟着提问的语言走，界面语言只在看不出时兜底，同一个会话可以换着来；
// 没人提问（任务、自动调查，带上限的回答）时按环境登记的 answer_language。
func TestAnswerLanguageFollowsQuestion(t *testing.T) {
	env := newTestEnv(t, false)
	recorder := &promptRecorder{inner: agent.NewDemoModel()}
	env.service.runner = agent.NewRunner(agent.FixedModel(recorder, "demo"), false)
	ctx := context.Background()
	conv, err := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	if err != nil {
		t.Fatal(err)
	}

	english := env.actor
	english.Language = agent.LanguageEnglish
	if _, err := env.service.Ask(ctx, english, conv.ID, "你好", (&eventLog{}).sink); err != nil {
		t.Fatal(err)
	}
	prompt := recorder.system()
	if !strings.Contains(prompt, "用用户这一次提问所用的语言回答") || strings.Contains(prompt, "Answer in English") {
		t.Fatalf("英文界面问中文时不应硬定英文，应跟着提问的语言：%.300q", prompt)
	}
	if !strings.Contains(prompt, "时用英文") {
		t.Fatal("看不出语言时用提问人的界面语言（英文）兜底")
	}
	if _, err := env.service.Ask(ctx, env.actor, conv.ID, "hello", (&eventLog{}).sink); err != nil {
		t.Fatal(err)
	}
	if prompt := recorder.system(); !strings.Contains(prompt, "用用户这一次提问所用的语言回答") || !strings.Contains(prompt, "时用中文") {
		t.Fatal("中文界面也跟着提问的语言，看不出时用中文")
	}

	// 没人提问（带上限）：按环境设定；测试环境没写 answer_language，用中文
	if _, err := env.service.AskWithLimits(ctx, conv.ID, "巡检一下", (&eventLog{}).sink, agent.Limits{MaxIterations: 3}); err != nil {
		t.Fatal(err)
	}
	if prompt := recorder.system(); !strings.Contains(prompt, "- 使用中文。") || strings.Contains(prompt, "用用户这一次提问所用的语言") {
		t.Fatal("无人提问时应按环境设定（默认中文）")
	}
	// 反例：一项上限都没给，AskWithLimits 也一定当成没人看着（以前按“有没有上限”推断，会被当成有人看着）
	if _, err := env.service.AskWithLimits(ctx, conv.ID, "patrol please", (&eventLog{}).sink, agent.Limits{}); err != nil {
		t.Fatal(err)
	}
	if prompt := recorder.system(); !strings.Contains(prompt, "- 使用中文。") || strings.Contains(prompt, "用用户这一次提问所用的语言") {
		t.Fatal("没给上限的后台提问也是没人看着")
	}
}
