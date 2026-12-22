package agent

// 审查以后复查时写的反例测试。

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
)

// 正常读完的流不能被当成断掉的重复记账（读到 EOF 以后再读一次也一样）。
func TestRound2NormalStreamCountedOnce(t *testing.T) {
	m := newMeter(func(string, int, []*schema.Message) (*schema.Message, int, bool) { return say("好了。"), 50, false })
	guard := newBudgetGuard(1_000_000)
	stream, err := (&budgetModel{inner: m, guard: guard}).Stream(context.Background(), []*schema.Message{schema.UserMessage("db01 为什么慢？")})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; {
		if _, err := stream.Recv(); err == io.EOF {
			i++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if guard.Used() != m.used {
		t.Fatalf("记了 %d，实际 %d", guard.Used(), m.used)
	}
}

// 到时长上限时主管和一个子 Agent 都正在调用模型：两次都要记上，用量页和实际差得很少；扫一遍上限，整轮都不超过。
func TestRound2TimeUpUsageMatchesReal(t *testing.T) {
	id := func(p string, n int) string { return p + string(rune('0'+n)) }
	script := func(role string, n int, input []*schema.Message) (*schema.Message, int, bool) {
		if role == "A2" { // 查一次以后一直想，直到被停
			if n == 1 {
				return call("b1", tc("check_host", `{"host":"b1"}`)), 100, false
			}
			return nil, 0, true
		}
		if role != "main" { // 查 6 次，每次 3000 字
			if n <= 6 {
				return call(id(role, n), tc("check_host", `{"host":"`+id(role, n)+`"}`)), 100, false
			}
			return say(role + " 查的都正常。"), 300, false
		}
		if contentHas(input[len(input)-1:], "不能再调用任何工具") {
			return say("整理好的答复 [E1]。"), 20000, false
		}
		switch {
		case n == 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"查甲","goal":"看甲"}`)), 100, false
		case contentHas(input, "「查甲」交了报告") && !contentHas(input, "查乙"):
			return call("m9", tc(NameDispatchAgent, `{"title":"查乙","goal":"看乙"}`)), 100, false
		case contentHas(input, "查乙"):
			return nil, 0, true
		}
		return call(id("m", n), tc(NameWaitAgents, `{"seconds":5}`)), 100, false
	}
	both := 0
	for limit := 0; limit <= 200_000; limit += 10_000 {
		if limit > 0 && limit < 60_000 {
			continue
		}
		m := newMeter(script)
		ctx, cancel := WithTimeLimit(context.Background(), 1200*time.Millisecond, false)
		res, err := NewRunner(nil, true).Run(ctx, meterInput(m, limit, 3000), (&sinkLog{}).sink)
		cancel()
		if err != nil {
			t.Logf("上限 %d：%v", limit, err)
			continue
		}
		m.mu.Lock()
		if m.broken["main"] > 0 && m.broken["A2"] > 0 {
			both++
		}
		got, real := res.Usage.Total(), m.used
		t.Logf("上限 %d：实际 %d，记了 %d，掐断 %v，每个角色输入 %v", limit, real, got, m.broken, m.inputs)
		m.mu.Unlock()
		if got < real*97/100 || got > real*103/100 {
			t.Errorf("上限 %d：实际用了 %d，用量页记了 %d", limit, real, got)
		}
		if limit > 0 && real > limit {
			t.Errorf("上限 %d：实际用了 %d，超过了", limit, real)
		}
	}
	if both == 0 {
		t.Fatal("测试前提：主管和子 Agent 要同时被掐断")
	}
}

// 有人点停止：子 Agent 正在调用的那次也要记进用量。
func TestRound2UserStopCountsSubAgent(t *testing.T) {
	m := newMeter(func(role string, n int, input []*schema.Message) (*schema.Message, int, bool) {
		if role == "A1" {
			return nil, 0, true
		}
		if n == 1 {
			return call("m1", tc(NameDispatchAgent, `{"title":"查 h1","goal":"看 h1"}`)), 100, false
		}
		return call("m"+string(rune('0'+n)), tc(NameWaitAgents, `{"seconds":5}`)), 100, false
	})
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	res, _ := NewRunner(nil, true).Run(ctx, meterInput(m, 0, 3000), (&sinkLog{}).sink)
	m.mu.Lock()
	defer m.mu.Unlock()
	if d := m.used - res.Usage.Total(); m.broken["A1"] == 0 || d > 200 || d < -200 {
		t.Errorf("实际 %d，记了 %d，掐断 %v", m.used, res.Usage.Total(), m.broken)
	}
}

// 叫错工具停下来时，还在跑的子 Agent 查到的东西要带上；停下以后不再调用主管模型。
func TestRound2WrongToolsKeepSubAgentResults(t *testing.T) {
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if role == "A1" {
			if n == 1 {
				return call("a1", tc("check_host", `{"host":"db01"}`))
			}
			time.Sleep(300 * time.Millisecond)
			return say("db01 正常。")
		}
		if n == 1 {
			return call("m1", tc(NameDispatchAgent, `{"title":"查 db01","goal":"看 db01"}`))
		}
		if contentHas(input[len(input)-1:], "不能再调用任何工具") {
			return say("整理：db01 正常 [E1]。")
		}
		time.Sleep(20 * time.Millisecond)
		return call("w"+strings.Repeat("x", n), tc("no_such_tool", `{}`))
	})
	res, err := NewRunner(nil, true).Run(context.Background(), teamInput(m, newHostTool(), NewLive()), (&sinkLog{}).sink)
	if err != nil || !res.Partial || !strings.Contains(res.Answer, "整理：db01 正常") {
		t.Fatalf("应带上子 Agent 查到的：%v %+v", err, res)
	}
	if n := m.count("main"); n != 1+maxWrongRounds+1 {
		t.Errorf("主管调用了 %d 次", n)
	}
}
