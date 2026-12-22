package agent

// 独立安全审查（子 Agent 名册、置顶、不看 token 上限派活）写的反例测试，照“应该怎样”写，不调用真实模型。

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
)

// P1：从头到尾没人看着（Background）、token 上限留空（不限）：子 Agent 照样只能查 6 步，
// 不能因为“没有 token 上限”就被当成有人看着放开。
func TestPanelReviewBackgroundNoTokenCapKeepsStepCap(t *testing.T) {
	for _, l := range []Limits{{Background: true, MaxIterations: 12}, {Background: true}} {
		m := deepScript(10, nil)
		in := teamInput(m, newHostTool(), nil) // 没人看着的回答没有 Live（不能发卡片、不能插话）
		in.Limits = l
		if !in.Limits.AlwaysUnattended() {
			t.Fatalf("%+v 应算从头到尾没人看着", l)
		}
		if _, err := NewRunner(nil, false).Run(context.Background(), in, (&sinkLog{}).sink); err != nil {
			t.Fatal(err)
		}
		if got := m.count("A1"); got != subAgentMaxIterations {
			t.Fatalf("%+v：没人看着、token 不限时子 Agent 也最多调用 %d 次模型，实际 %d 次", l, subAgentMaxIterations, got)
		}
		for _, name := range m.toolsOf("main") {
			if name == NameAskUser {
				t.Fatalf("%+v：没人看着的回答不该给主管询问卡片：%v", l, m.toolsOf("main"))
			}
		}
	}
}

// P2：从头到尾没人看着、token 不限：整轮照样最多派两批、一共 12 个（重启也算），第三批要被拒。
func TestPanelReviewBackgroundNoTokenCapKeepsBatchCap(t *testing.T) {
	var mu sync.Mutex
	rejected := ""
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if strings.HasPrefix(role, "A") {
			return say("报告：" + role + " 查完了。")
		}
		batch := func(id string, from int) *schema.Message {
			var calls [][2]string
			for i := from; i < from+6; i++ {
				calls = append(calls, tc(NameDispatchAgent, fmt.Sprintf(`{"title":"查 %d","goal":"g"}`, i)))
			}
			calls = append(calls, tc(NameWaitAgents, `{"seconds":10}`))
			return call(id, calls...)
		}
		switch n {
		case 1:
			return batch("m1", 1)
		case 2:
			return batch("m2", 7)
		case 3:
			return batch("m3", 13)
		case 4:
			mu.Lock()
			rejected = lastContent(input)
			for _, msg := range input {
				if strings.Contains(msg.Content, "已经派满") {
					rejected = msg.Content
				}
			}
			mu.Unlock()
			return say("结论")
		}
		return say("结论")
	})
	in := teamInput(m, newHostTool(), nil)
	in.Limits = Limits{Background: true, MaxIterations: 12}
	res, err := NewRunner(nil, false).Run(context.Background(), in, (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Agents) > maxDispatchRounds*6 {
		t.Fatalf("没人看着、token 不限时整轮也最多 %d 个子 Agent，实际 %d 个", maxDispatchRounds*6, len(res.Agents))
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(rejected, "已经派满") {
		t.Fatalf("第三批应被拒（已经派满），主管看到的是：%.300q", rejected)
	}
}

// P3：从头到尾没人看着、token 上限刚够派活（6 万～10 万，以前要 10 万才给派活工具）：主管一次派 6 个、
// 子 Agent 第一次调用同时在路上，整轮加起来也不能超过上限。
func TestPanelReviewSmallCapTeamStaysWithinCap(t *testing.T) {
	for _, limit := range []int{minTeamCap, 70000, 80000, 99999} {
		usage := func(msg *schema.Message, in, out int) *schema.Message {
			msg.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: in, CompletionTokens: out, TotalTokens: in + out}}
			return msg
		}
		var arrived atomic.Int32
		allSent := make(chan struct{})
		var closeOnce sync.Once
		release := func() { closeOnce.Do(func() { close(allSent) }) }
		time.AfterFunc(time.Second, release) // 额度不够时有的派不出去：最多等 1 秒
		var once sync.Map
		m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
			if strings.HasPrefix(role, "A") {
				if n == 1 {
					if _, dup := once.LoadOrStore(role, true); !dup && arrived.Add(1) == 6 {
						release()
					}
					select {
					case <-allSent:
					case <-time.After(2 * time.Second):
					}
					return usage(call(role+"-1", tc("check_host", `{"host":"`+role+`"}`)), 12000, 2000)
				}
				return usage(say("报告"), 12000, 500)
			}
			if n == 1 {
				var calls [][2]string
				for i := 1; i <= 6; i++ {
					calls = append(calls, tc(NameDispatchAgent, fmt.Sprintf(`{"title":"查 %d","goal":"g"}`, i)))
				}
				calls = append(calls, tc(NameWaitAgents, `{"seconds":5}`))
				return usage(call("m1", calls...), 15000, 500)
			}
			if n > maxScriptWaits {
				return usage(say("结论"), 1000, 100)
			}
			if contentHas(input, "交了报告") || n > 3 {
				return usage(say("结论"), 16000, 800)
			}
			return usage(call(fmt.Sprintf("m%d", n), tc(NameWaitAgents, `{"seconds":5}`)), 16000, 200)
		})
		in := teamInput(m, newHostTool(), nil)
		in.Limits = Limits{Background: true, MaxTokens: limit, MaxIterations: 12}
		res, err := NewRunner(nil, false).Run(context.Background(), in, (&sinkLog{}).sink)
		if err != nil {
			t.Fatal(err)
		}
		total := res.Usage.Total()
		t.Logf("上限 %d：派出 %d 个，实际用掉 %d，Partial=%v", limit, len(res.Agents), total, res.Partial)
		if total > limit {
			t.Errorf("上限 %d：整轮用量 %d 超过了上限", limit, total)
		}
	}
}
