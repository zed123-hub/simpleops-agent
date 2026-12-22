package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
)

// slowTool 第一次马上有结果，之后一直查到被取消。
type slowTool struct{ echoTool }

func (t *slowTool) InvokableRun(ctx context.Context, args string, opts ...tool.Option) (string, error) {
	result, err := t.echoTool.InvokableRun(ctx, args, opts...)
	if t.calls > 1 {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return result, err
}

// 快到时长上限：停止继续查，用已经查到的结果写阶段性答复，不再整轮失败、结论为空。
func TestTimeLimitGivesPartialAnswer(t *testing.T) {
	m := &linesModel{script: []*schema.Message{
		callMessage("c1", "check_db", `{"n":1}`),
		callMessage("c2", "check_db", `{"n":2}`),
		schema.AssistantMessage("目前有 8 个连接 [E1]。", nil),
	}}
	ctx, cancel := WithTimeLimit(context.Background(), 400*time.Millisecond, false)
	defer cancel()
	start := time.Now()
	res, err := NewRunner(nil, true).Run(ctx, linesInput(m, &slowTool{}), (&sinkLog{}).sink)
	if err != nil {
		t.Fatalf("到时长上限不该整轮失败：%v", err)
	}
	if !res.Partial || !strings.HasPrefix(res.Answer, PartialPrefix+"时长上限") || !strings.Contains(res.Answer, "目前有 8 个连接 [E1]。") {
		t.Fatalf("要给阶段性答复：%+v", res)
	}
	if took := time.Since(start); took > 400*time.Millisecond {
		t.Fatalf("要在到点之前就停下来写：用了 %s", took)
	}
	if res.Checkpoint == nil {
		t.Fatal("进度要存着，之后能接着查")
	}
}

// 一条都没查到就到点了：不调用模型写结论，直接说明原因。
func TestTimeLimitWithoutResults(t *testing.T) {
	ctx, cancel := WithTimeLimit(context.Background(), 100*time.Millisecond, false)
	defer cancel()
	m := &typingModel{}
	_, err := NewRunner(nil, true).Run(ctx, linesInput(m, &echoTool{}), (&sinkLog{}).sink)
	if err == nil || !strings.Contains(err.Error(), "还没有查到任何结果") {
		t.Fatalf("应说明到了时长上限、什么都没查到：%v", err)
	}
	if m.calls != 1 {
		t.Fatalf("没有结果时不该再调用模型：%d 次", m.calls)
	}
}

// typingModel 慢慢写最终答复：每 20 毫秒写 chunk，写完 chunks 段结束。chunks 为 0 时一直不出字（等到被取消）。
type typingModel struct {
	calls  int
	chunks int
}

func (m *typingModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	panic("测试只用流式")
}

func (m *typingModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func (m *typingModel) Stream(ctx context.Context, _ []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	m.calls++
	sr, sw := schema.Pipe[*schema.Message](1)
	go func() {
		defer sw.Close()
		for i := 0; m.chunks == 0 || i < m.chunks; i++ {
			select {
			case <-ctx.Done():
				sw.Send(nil, ctx.Err())
				return
			case <-time.After(20 * time.Millisecond):
			}
			if m.chunks > 0 {
				sw.Send(schema.AssistantMessage(strings.Repeat("字", 40), nil), nil)
			}
		}
	}()
	return sr, nil
}

// 快到点时模型正在写最终答复：让它写完，不掐断重写。
func TestTimeLimitLetsAnswerFinish(t *testing.T) {
	ctx, cancel := WithTimeLimit(context.Background(), 200*time.Millisecond, false)
	defer cancel()
	m := &typingModel{chunks: 20} // 写完约 400 毫秒，超过上限
	res, err := NewRunner(nil, true).Run(ctx, linesInput(m, &echoTool{}), (&sinkLog{}).sink)
	if err != nil || res.Partial || res.Answer != strings.Repeat("字", 800) || m.calls != 1 {
		t.Fatalf("应写完：%v partial=%v 调用 %d 次 %d 字", err, res.Partial, m.calls, len([]rune(res.Answer)))
	}
}

// 该交复核没交、直接写了答复时，这段字先攒着不推给页面（hold.go）：快到点时一样算“正在写”，让它写完。
func TestTimeLimitLetsHeldAnswerFinish(t *testing.T) {
	answer := strings.Repeat("字", 400)
	m := newScript(func(_ string, n int, _ []*schema.Message) *schema.Message {
		if n == 1 {
			return call("m1", tc("check_host", `{"host":"db01"}`), tc("check_host", `{"host":"web01"}`), tc("check_host", `{"host":"web02"}`))
		}
		return say(answer)
	})
	m.chunked, m.typing = true, 10*time.Millisecond // 写完约 1 秒，超过停止继续查的时间（0.5 秒）
	in := teamInput(m, newHostTool(), NewLive())
	in.Team.Review = true
	ctx, cancel := WithTimeLimit(context.Background(), time.Second, false)
	defer cancel()
	log := &sinkLog{}
	res, err := NewRunner(nil, true).Run(ctx, in, log.sink)
	if err != nil || res.Partial || res.Answer != answer {
		t.Fatalf("应写完：%v partial=%v %q", err, res.Partial, res.Answer)
	}
	if text, deltas, _ := answerText(log); text != answer || deltas != 1 {
		t.Fatalf("这份答复应是攒着、写完一次推出去的：%d 段", deltas)
	}
}

// 主管先写了答复、在等子 Agent 时到点了：写好的那份不含子 Agent 查到的，连它们的结果一起重新整理。
func TestTimeLimitWhileWaitingForAgents(t *testing.T) {
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if role == "A1" {
			if n == 1 {
				return call("a1", tc("check_host", `{"host":"db01"}`))
			}
			time.Sleep(600 * time.Millisecond) // 一直没交报告
			return say("db01 磁盘 80%。")
		}
		switch n {
		case 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"查 db01","goal":"看 db01"}`))
		case 2:
			return say("先写的答复：db01 还在查。")
		}
		if !contentHas(input, "db01 正常") {
			return say("没带上子 Agent 查到的结果")
		}
		return say("整理后的答复：db01 正常 [E1]。")
	})
	m.chunked = true
	ctx, cancel := WithTimeLimit(context.Background(), 600*time.Millisecond, false)
	defer cancel()
	res, err := NewRunner(nil, true).Run(ctx, teamInput(m, newHostTool(), NewLive()), (&sinkLog{}).sink)
	if err != nil || !res.Partial || !strings.Contains(res.Answer, "时长上限") || !strings.Contains(res.Answer, "整理后的答复") {
		t.Fatalf("应按已经查到的全部结果整理：%v %+v", err, res)
	}
}

// 本地模型不限时长。
func TestTimeLimitSkipsLocalModel(t *testing.T) {
	ctx, cancel := WithTimeLimit(context.Background(), time.Millisecond, true)
	defer cancel()
	if _, ok := ctx.Deadline(); ok || timeLimitFrom(ctx).limit != 0 {
		t.Fatal("本地模型不该有时长上限")
	}
}
