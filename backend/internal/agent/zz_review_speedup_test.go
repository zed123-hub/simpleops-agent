package agent

// 独立安全审查（主管攒齐报告再看）写的反例测试（照“应该怎样”写）。
//
// desk.ready 改成“子 Agent 都交完 / 有要主管拍板的事”才叫醒主管以后，“最后一个在跑的子 Agent 结束”本身就成了叫醒条件。
// 子 Agent 交报告、出错走 team.finishAgent，会叫醒主管；但被 stop_agent 停掉的那个不走 finishAgent（team.stop 只改状态、
// runAgent 看到 errAgentStopped 直接返回），没人叫醒主管：主管要是正在 wait_agents（或 review_findings 替它等）里，
// 就一直睡到等待时限（不写秒数 2 分钟，最长 10 分钟），已经到了的报告也压在收件箱里。
// 改之前 wait 一进来就交已经到的报告，所以这是那次改动带进来的。

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
)

// 单元：A1 已经交了报告（攒着，因为 A2 还在查），主管在等；这时 A2 被停掉——主管应该马上醒、拿到 A1 的报告。
func TestRecheckStopLastRunningWakesSupervisor(t *testing.T) {
	tm := newTeam(context.Background(), nil, ModelChoice{}, nil, nil, nil, nil, nil, NewTrace(nil), nil)
	_, cancel := context.WithCancelCause(context.Background())
	a1 := &subAgent{id: "A1", title: "查 db01", status: agentRunning}
	a2 := &subAgent{id: "A2", title: "查 web01", status: agentRunning, cancel: cancel}
	tm.agents = []*subAgent{a1, a2}
	d := newDesk(tm, NewLive(), NewTrace(nil), nil)
	tm.finishAgent(a1, agentDone, "db01 正常", "")

	const limit = 3 * time.Second
	done := make(chan string, 1)
	go func() {
		text, _ := d.wait(context.Background(), limit)
		done <- text
	}()
	time.Sleep(200 * time.Millisecond) // 让主管先进到等待里
	if _, err := tm.stop("A2", "不用查了"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	select {
	case text := <-done:
		if !strings.Contains(text, "db01 正常") {
			t.Fatalf("醒来时应交 A1 的报告：%q", text)
		}
	case <-time.After(limit + time.Second):
		t.Fatal("没返回")
	}
	if waited := time.Since(start); waited > time.Second {
		t.Fatalf("停掉最后一个在跑的子 Agent 后主管没被叫醒，一直等到时限（%v）才拿到已经到的报告", waited.Round(100*time.Millisecond))
	}
}

// 走一遍真实流程：主管同一步里 stop_agent 停掉慢的那个、再 wait_agents 等剩下的（工具节点并行执行，谁先谁后不一定）。
// 量主管这一步等了多久：停掉以后已经没有在跑的子 Agent，不该等到 wait_agents 写的秒数。
func TestRecheckStopAndWaitSameStep(t *testing.T) {
	const rounds = 10
	slow := 0
	for i := 0; i < rounds; i++ {
		var mu sync.Mutex
		var stepAt []time.Time
		ht := newHostTool()
		m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
			if role != "main" {
				if contentHas(input, "你的活：二") {
					time.Sleep(1500 * time.Millisecond) // 查得慢，主管决定不要了
					return say("二的报告。")
				}
				return say("一的报告。")
			}
			mu.Lock()
			stepAt = append(stepAt, time.Now())
			mu.Unlock()
			switch n {
			case 1:
				return call("m1", tc(NameDispatchAgent, `{"title":"一","goal":"g"}`), tc(NameDispatchAgent, `{"title":"二","goal":"g"}`))
			case 2:
				time.Sleep(100 * time.Millisecond) // 一 先交上来（攒着：二还在查）
				return call("m2", tc(NameWaitAgents, `{"seconds":6}`), tc(NameStopAgent, `{"agent":"二","reason":"不用查了"}`))
			}
			return say("完成。")
		})
		if _, err := NewRunner(nil, false).Run(context.Background(), teamInput(m, ht, NewLive()), (&sinkLog{}).sink); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		if len(stepAt) >= 3 && stepAt[2].Sub(stepAt[1]) > 4*time.Second {
			slow++
		}
		mu.Unlock()
	}
	if slow > 0 {
		t.Fatalf("%d 次里有 %d 次：同一步停掉最后一个在跑的子 Agent 再等，主管一直睡到 wait_agents 的时限", rounds, slow)
	}
}

// 后来补的一条（rc.18 就有）：已经到的报告上一步交给主管了、收件箱是空的，
// 主管在等时停掉最后一个在跑的。停掉子 Agent 时主管会被叫醒，但醒来时 collectIfReady 返回空（该交、可没东西交），
// 循环接着等，还是睡到时限。用户插话“先不查这个”时主管先被叫醒、把收件箱取空，再同一步 stop_agent + wait_agents，正好是这样。
func TestRecheckStopLastRunningEmptyInbox(t *testing.T) {
	tm := newTeam(context.Background(), nil, ModelChoice{}, nil, nil, nil, nil, nil, NewTrace(nil), nil)
	_, cancel := context.WithCancelCause(context.Background())
	a1 := &subAgent{id: "A1", title: "查 db01", status: agentRunning}
	a2 := &subAgent{id: "A2", title: "查 web01", status: agentRunning, cancel: cancel}
	tm.agents = []*subAgent{a1, a2}
	d := newDesk(tm, NewLive(), NewTrace(nil), nil)
	tm.finishAgent(a1, agentDone, "db01 正常", "")
	_ = d.collect() // 主管上一步已经看过 A1 的报告

	const limit = 3 * time.Second
	done := make(chan struct{})
	go func() {
		_, _ = d.wait(context.Background(), limit)
		close(done)
	}()
	time.Sleep(200 * time.Millisecond)
	if _, err := tm.stop("A2", "不用查了"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	<-done
	if waited := time.Since(start); waited > time.Second {
		t.Fatalf("停掉最后一个在跑的、收件箱又是空的：主管一直等到时限（%v）", waited.Round(100*time.Millisecond))
	}
}
