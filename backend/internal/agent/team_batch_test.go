package agent

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// 主管攒齐再叫醒（rc.18 上一道分头查的题，主管调了 8 次模型，大半是“来一份报告醒一次”）：
// wait_agents 等到子 Agent 全部交完报告才返回，普通的报告和发给主管的情况通报攒着一起交；
// 真要主管拍板的才提前叫醒：有子 Agent 在等主管回复、子 Agent 互相等、用户插话或回答卡片。
// 等到时间还没交齐，先交已经到的，再附上每个子 Agent 的状态。

// 三个子 Agent 先后交报告，其中一个先发了一条情况通报：主管只在派活、等、写答复时各调一次模型。
// 改之前每来一份报告（和那条通报）都叫醒一次主管，要调 6 次左右。
func TestSupervisorWakesOnceForAllReports(t *testing.T) {
	ht := newHostTool()
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		switch role {
		case "A1", "A2", "A3":
			// 谁拿到哪个编号不一定（同一步派的三个并行执行），按编号错开交报告的时间
			delay := map[string]time.Duration{"A1": 0, "A2": 250 * time.Millisecond, "A3": 500 * time.Millisecond}[role]
			switch n {
			case 1:
				if role == "A1" {
					return call("a1-msg", tc(NameSendMessage, `{"to":"main","text":"先说一声：db01 的 CPU 正常，接着看磁盘"}`))
				}
				time.Sleep(delay)
				return say(role + " 报告：正常。")
			}
			return say(role + " 报告：正常。")
		}
		switch {
		case n == 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"一","goal":"g"}`),
				tc(NameDispatchAgent, `{"title":"二","goal":"g"}`), tc(NameDispatchAgent, `{"title":"三","goal":"g"}`))
		case contentHas(input, "「一」交了报告") && contentHas(input, "「二」交了报告") && contentHas(input, "「三」交了报告"):
			return say("完成。")
		case n > maxScriptWaits:
			return say("没等到三份报告。")
		}
		return call(fmt.Sprintf("m%d", n), tc(NameWaitAgents, `{"seconds":10}`))
	})
	res, err := NewRunner(nil, false).Run(context.Background(), teamInput(m, ht, NewLive()), (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if res.Answer != "完成。" {
		t.Fatalf("应收齐三份报告再写：%q", res.Answer)
	}
	if !contentHas(m.inputs["main"][len(m.inputs["main"])-1], "发来消息") {
		t.Fatal("情况通报应和报告一起交给主管")
	}
	if got := m.count("main"); got != 3 {
		t.Fatalf("主管应只调 3 次模型（派活、等、写答复），实际 %d 次", got)
	}
}

var waitingHeader = regexp.MustCompile(`子 Agent (A\d+)「一」在等你回复`)

// 子 Agent 发消息问主管、接着等主管回复：主管马上被叫醒（不等别的子 Agent 交完），回了它就接着查。
func TestSubAgentWaitingOnMainWakesSupervisor(t *testing.T) {
	ht := newHostTool()
	var replied, earlyWake bool
	// 主管回了“一”以后才放“二”交报告：不靠睡多久（机器忙时会对不上）。主管一直没被叫醒时 5 秒后也放，测试照样失败、不会卡住
	release, once := make(chan struct{}), sync.Once{}
	letGo := func() { once.Do(func() { close(release) }) }
	time.AfterFunc(5*time.Second, letGo)
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if role != "main" {
			// 拿到“一”的问主管，拿到“二”的一直在查
			if contentHas(input, "你的活：二") {
				if n == 1 {
					<-release
				}
				return say("二的报告。")
			}
			switch n {
			case 1:
				return call(role+"-ask", tc(NameSendMessage, `{"to":"main","text":"要不要接着查 db01 的慢查询日志？"}`))
			case 2:
				return call(role+"-wait", tc(NameWaitReply, `{"from":"main","seconds":20}`))
			}
			if contentHas(input, "查吧") {
				return say("一的报告：按主管说的查了。")
			}
			return say("一的报告：没等到主管回复。")
		}
		switch {
		case n == 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"一","goal":"g"}`), tc(NameDispatchAgent, `{"title":"二","goal":"g"}`))
		case contentHas(input, "「一」交了报告") && contentHas(input, "「二」交了报告"):
			return say("完成。")
		case n > maxScriptWaits:
			return say("没等到两份报告。")
		case !replied:
			for _, msg := range input {
				if hit := waitingHeader.FindStringSubmatch(msg.Content); hit != nil {
					replied = true
					earlyWake = !contentHas(input, "「二」交了报告")
					letGo()
					return call(fmt.Sprintf("m%d", n), tc(NameMessageAgent, `{"to":"`+hit[1]+`","text":"查吧"}`))
				}
			}
		}
		return call(fmt.Sprintf("m%d", n), tc(NameWaitAgents, `{"seconds":10}`))
	})
	start := time.Now()
	res, err := NewRunner(nil, false).Run(context.Background(), teamInput(m, ht, NewLive()), (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if res.Answer != "完成。" {
		t.Fatalf("应收齐两份报告再写：%q", res.Answer)
	}
	if !replied || !earlyWake {
		t.Fatalf("子 Agent 在等主管回复时应马上叫醒主管（不等别的子 Agent 交完）：replied=%v early=%v", replied, earlyWake)
	}
	if !strings.Contains(m.lastInput("main"), "按主管说的查了") {
		t.Fatal("主管回了以后，等着的子 Agent 应收到回复接着查")
	}
	if time.Since(start) > 6*time.Second {
		t.Fatal("不该等到子 Agent 的等待超时")
	}
}

// 等到时间还没交齐：先交已经到的报告，并附上每个子 Agent 的状态（主管能看出谁还在查）。
func TestWaitTimeoutHandsOverWhatArrived(t *testing.T) {
	ht := newHostTool()
	// 不靠睡多久（机器忙时会对不上）：主管第二次调用模型（要去等了）才放“一”交报告，第三次才放“二”，
	// 这样等到时限时一定只有“一”的报告
	waiting, release := make(chan struct{}), make(chan struct{})
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if role != "main" {
			if contentHas(input, "你的活：二") {
				<-release
				return say("二的报告。")
			}
			<-waiting
			return say("一的报告。")
		}
		switch {
		case n == 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"一","goal":"g"}`), tc(NameDispatchAgent, `{"title":"二","goal":"g"}`))
		case n == 2:
			close(waiting)
			return call("m2", tc(NameWaitAgents, `{"seconds":1}`))
		case n == 3:
			close(release)
		case contentHas(input, "「一」交了报告") && contentHas(input, "「二」交了报告"):
			return say("完成。")
		case n > maxScriptWaits:
			return say("没等到两份报告。")
		}
		return call(fmt.Sprintf("m%d", n), tc(NameWaitAgents, `{"seconds":10}`))
	})
	res, err := NewRunner(nil, false).Run(context.Background(), teamInput(m, ht, NewLive()), (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if res.Answer != "完成。" {
		t.Fatalf("应收齐两份报告再写：%q", res.Answer)
	}
	third := m.inputs["main"][2]
	last := third[len(third)-1].Content
	if !strings.Contains(last, "「一」交了报告") || strings.Contains(last, "「二」交了报告") {
		t.Fatalf("等到时间时应先交已经到的那份：%s", last)
	}
	if !strings.Contains(last, "查询中") {
		t.Fatalf("等到时间时应附上还在查的子 Agent 的状态：%s", last)
	}
}

// countingModel 数主管调了几次模型（演示模型的主管和子 Agent 是同一个模型，按系统提示词分）。
type countingModel struct {
	inner model.ToolCallingChatModel
	mu    *sync.Mutex
	main  *int
}

func newCountingModel(inner model.ToolCallingChatModel) *countingModel {
	return &countingModel{inner: inner, mu: &sync.Mutex{}, main: new(int)}
}

func (c *countingModel) note(input []*schema.Message) {
	if roleOf(input) == "main" {
		c.mu.Lock()
		*c.main++
		c.mu.Unlock()
	}
}

func (c *countingModel) mainCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return *c.main
}

func (c *countingModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	c.note(input)
	return c.inner.Generate(ctx, input, opts...)
}

func (c *countingModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	c.note(input)
	return c.inner.Stream(ctx, input, opts...)
}

func (c *countingModel) WithTools(infos []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	inner, err := c.inner.WithTools(infos)
	if err != nil {
		return nil, err
	}
	return &countingModel{inner: inner, mu: c.mu, main: c.main}, nil
}

// 演示模型走一遍“分头查 + 复核”：主管派活、等（两份报告一起到）、交复核、写答复，共 4 次。
// 改之前第一份报告一到就醒，复核被退回、再等、再交，要多调好几次。
func TestDemoTeamSupervisorCalls(t *testing.T) {
	cm := newCountingModel(NewDemoModel())
	in := teamInput(cm, newHostTool(), NewLive())
	in.Question = "分头查一下服务器和 CPU"
	in.Team.Review = true
	res, err := NewRunner(nil, true).Run(context.Background(), in, (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Answer, "两个子 Agent 都交了报告") {
		t.Fatalf("答复不对：%q", res.Answer)
	}
	t.Logf("主管调了 %d 次模型", cm.mainCalls())
	if got := cm.mainCalls(); got != 4 {
		t.Fatalf("主管应调 4 次模型（派活、等、交复核、写答复），实际 %d 次", got)
	}
}
