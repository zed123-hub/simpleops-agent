package agent

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/schema"
)

// 有人看着时子 Agent 不限步数、消息条数和派活批数（有人看着的会话，上限不该限制子 Agent 的能力）；
// 页面关掉以后（TeamOptions.Watched 变 false）按已经用掉的回到 6 步、5 条、两批；任务和故障自动调查（没有 Watched）一直按上限。
// 前三条在改之前是红的（不管有没有人看，子 Agent 都只能查 6 步、发 5 条、派两批）。

// deepScript：主管派一个子 Agent「深查」，它要查 steps 台主机（每步一台，主机名不同，不会被重复查询拦下）才写报告；
// 主管等到报告就把收到的原样写进答复。onStep 在子 Agent 每次调用模型时调用（n 是第几次）。
func deepScript(steps int, onStep func(n int)) *scriptModel {
	return newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if role == "A1" {
			if onStep != nil {
				onStep(n)
			}
			if n <= steps {
				return call(fmt.Sprintf("a1-%d", n), tc("check_host", fmt.Sprintf(`{"host":"h%d"}`, n)))
			}
			return say(fmt.Sprintf("深查报告：%d 台都查完了。", steps))
		}
		switch {
		case n == 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"深查","goal":"把每台主机都查一遍","tools":["check_host"]}`))
		case contentHas(input, "「深查」交了报告"):
			return say("完成：" + lastContent(input))
		case n > maxScriptWaits:
			return say("没等到报告。")
		}
		return call(fmt.Sprintf("m%d", n), tc(NameWaitAgents, `{"seconds":10}`))
	})
}

// lastContent 是输入里最后一条消息的内容（主管收到的报告在这里）。
func lastContent(input []*schema.Message) string {
	if len(input) == 0 {
		return ""
	}
	return input[len(input)-1].Content
}

func watchedInput(m *scriptModel, watched func() bool) TurnInput {
	in := teamInput(m, newHostTool(), NewLive())
	in.Team.Watched = watched
	return in
}

// 有人看着：子 Agent 查 10 步照样查完、自己写报告，不被 6 步截住。
func TestWatchedSubAgentHasNoStepCap(t *testing.T) {
	m := deepScript(10, nil)
	res, err := NewRunner(nil, false).Run(context.Background(), watchedInput(m, func() bool { return true }), (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.count("A1"); got != 11 {
		t.Fatalf("有人看着时子 Agent 应查完 10 步再写报告（共 11 次调用），实际 %d 次", got)
	}
	if !strings.Contains(res.Answer, "10 台都查完了") || strings.Contains(res.Answer, "上限") {
		t.Fatalf("应是子 Agent 自己写的报告，不是到上限后程序列的：%q", res.Answer)
	}
}

// 页面关掉了（没人看着）：子 Agent 查满 6 步就不再调用模型，由程序按查到的结果交报告，并说明是因为没人看着。
func TestUnwatchedSubAgentStopsAtSix(t *testing.T) {
	m := deepScript(10, nil)
	res, err := NewRunner(nil, false).Run(context.Background(), watchedInput(m, func() bool { return false }), (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.count("A1"); got != subAgentMaxIterations {
		t.Fatalf("没人看着时子 Agent 最多调用 %d 次模型，实际 %d 次", subAgentMaxIterations, got)
	}
	if !strings.Contains(res.Answer, "页面已经关掉") || !strings.Contains(res.Answer, "没有写完报告") {
		t.Fatalf("到上限应由程序列结果、写明是页面关掉了：%q", res.Answer)
	}
}

// 查到一半页面关掉：已经查了 8 步的，下一步就不再调用模型（按已经用掉的算，不重新数 6 步）。
func TestPageClosedMidRunCapsSubAgent(t *testing.T) {
	var closed atomic.Bool
	m := deepScript(10, func(n int) {
		if n == 8 {
			closed.Store(true)
		}
	})
	res, err := NewRunner(nil, false).Run(context.Background(), watchedInput(m, func() bool { return !closed.Load() }), (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.count("A1"); got != 8 {
		t.Fatalf("第 8 步时页面关掉，之后不该再调用模型，实际调用了 %d 次", got)
	}
	if !strings.Contains(res.Answer, "页面已经关掉") {
		t.Fatalf("应写明是页面关掉后到了上限：%q", res.Answer)
	}
}

// 任务、故障自动调查（没有 Watched）：照旧最多 6 步，原因不提页面。
func TestUnattendedSubAgentKeepsSixSteps(t *testing.T) {
	m := deepScript(10, nil)
	res, err := NewRunner(nil, false).Run(context.Background(), watchedInput(m, nil), (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.count("A1"); got != subAgentMaxIterations {
		t.Fatalf("没人看着的回答子 Agent 最多调用 %d 次模型，实际 %d 次", subAgentMaxIterations, got)
	}
	if !strings.Contains(res.Answer, fmt.Sprintf("最多 %d 轮", subAgentMaxIterations)) || strings.Contains(res.Answer, "页面") {
		t.Fatalf("到上限的原因应是子 Agent 的轮数上限：%q", res.Answer)
	}
}

// chattyScript：子 Agent 一步里给主管发 7 条消息，下一步看到结果再写报告（放在一步里发，没人看着时 6 步的上限不会先截住它）；
// 主管等到报告就把收到的写进答复。
func chattyScript() *scriptModel {
	return newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if role == "A1" {
			if n == 1 {
				var sends [][2]string
				for i := 1; i <= 7; i++ {
					sends = append(sends, tc(NameSendMessage, fmt.Sprintf(`{"to":"main","text":"第%d条进展"}`, i)))
				}
				return call("a1", sends...)
			}
			return say("报告：发完了。")
		}
		switch {
		case n == 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"多说","goal":"g"}`))
		case contentHas(input, "「多说」交了报告"):
			var b strings.Builder
			for _, msg := range input {
				b.WriteString(msg.Content + "\n")
			}
			return say(b.String())
		case n > maxScriptWaits:
			return say("没等到报告。")
		}
		return call(fmt.Sprintf("m%d", n), tc(NameWaitAgents, `{"seconds":10}`))
	})
}

// 消息条数：有人看着时 7 条都送到主管；没人看着时只送到 5 条，第 6 条起告诉子 Agent 已经发满。
func TestSubAgentMessagesCappedOnlyWhenUnwatched(t *testing.T) {
	for _, tc := range []struct {
		name      string
		watched   bool
		delivered int
	}{{"有人看着", true, 7}, {"没人看着", false, maxAgentMessages}} {
		t.Run(tc.name, func(t *testing.T) {
			m := chattyScript()
			watched := tc.watched
			res, err := NewRunner(nil, false).Run(context.Background(), watchedInput(m, func() bool { return watched }), (&sinkLog{}).sink)
			if err != nil {
				t.Fatal(err)
			}
			got := 0
			for i := 1; i <= 7; i++ {
				if strings.Contains(res.Answer, fmt.Sprintf("第%d条进展", i)) {
					got++
				}
			}
			if got != tc.delivered {
				t.Fatalf("应送到主管 %d 条，实际 %d 条", tc.delivered, got)
			}
			refused := strings.Contains(m.lastInput("A1"), "已经发满")
			if refused == tc.watched {
				t.Fatalf("有人看着=%v 时，子 Agent 收到“已经发满”=%v，不对", tc.watched, refused)
			}
		})
	}
}

// batchScript：主管一批派一个，交了报告再派下一批，一共想派 3 批；第 3 批派不出去就照实写。
func batchScript() *scriptModel {
	return newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if strings.HasPrefix(role, "A") {
			return say(role + " 报告：好了。")
		}
		last := lastContent(input)
		switch {
		case n == 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"第一批","goal":"g"}`))
		case strings.Contains(last, "「第一批」交了报告"):
			return call(fmt.Sprintf("m%d", n), tc(NameDispatchAgent, `{"title":"第二批","goal":"g"}`))
		case strings.Contains(last, "「第二批」交了报告"):
			return call(fmt.Sprintf("m%d", n), tc(NameDispatchAgent, `{"title":"第三批","goal":"g"}`))
		case strings.Contains(last, "已经派满"):
			return say("第三批派不出去：" + last)
		case strings.Contains(last, "「第三批」交了报告"):
			return say("三批都派了。")
		case n > maxScriptWaits:
			return say("没等到报告。")
		}
		return call(fmt.Sprintf("m%d", n), tc(NameWaitAgents, `{"seconds":10}`))
	})
}

// 派活批数：有人看着时能派第 3 批；没人看着时第 3 批被拦下，原因写明是页面关掉了。
func TestDispatchRoundsCappedOnlyWhenUnwatched(t *testing.T) {
	m := batchScript()
	res, err := NewRunner(nil, false).Run(context.Background(), watchedInput(m, func() bool { return true }), (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if res.Answer != "三批都派了。" {
		t.Fatalf("有人看着时应能派第 3 批：%q", res.Answer)
	}

	m = batchScript()
	res, err = NewRunner(nil, false).Run(context.Background(), watchedInput(m, func() bool { return false }), (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.Answer, "第三批派不出去") || !strings.Contains(res.Answer, "页面已经关掉") {
		t.Fatalf("没人看着时第 3 批应被拦下、写明页面关掉了：%q", res.Answer)
	}
	if m.count("A3") != 0 {
		t.Fatal("被拦下的第 3 批不该跑起来")
	}
}

// 有人看着时一共派的个数也不封顶（以前最多 2 × 同时几个）；页面关掉后按已经派过的个数拦。
func TestTotalAgentsCappedOnlyWhenUnwatched(t *testing.T) {
	var closed atomic.Bool
	tm := newTeam(context.Background(), nil, ModelChoice{}, nil, nil, nil, nil, nil, NewTrace(nil), nil)
	tm.maxRunning = 1
	tm.watched = func() bool { return !closed.Load() }
	for i := range 2*tm.maxRunning + 3 {
		tm.mu.Lock()
		sa, err := tm.startLocked(fmt.Sprintf("第%d个", i+1), "g", nil, "", "派活")
		if err == nil {
			sa.status = agentDone // 交了报告，下一个算新的一批
		}
		tm.mu.Unlock()
		if err != nil {
			t.Fatalf("有人看着时第 %d 个不该被拦：%v", i+1, err)
		}
	}
	closed.Store(true)
	tm.mu.Lock()
	_, err := tm.startLocked("页面关掉后", "g", nil, "", "派活")
	tm.mu.Unlock()
	if err == nil || !strings.Contains(err.Error(), "页面已经关掉") {
		t.Fatalf("页面关掉后应按已经派过的拦下：%v", err)
	}
}

// 续查的提示词只列最后 resumeMaxReports 个子 Agent 的报告：有人看着时一轮能派几十个，全列会把续查那一轮的提示词撑得很长。
// 更早的写一句略去了几个。
func TestResumePromptListsLatestReports(t *testing.T) {
	cp := &Checkpoint{Question: "q", Reason: "r"}
	for i := 1; i <= resumeMaxReports+5; i++ {
		cp.Reports = append(cp.Reports, CheckpointReport{Title: fmt.Sprintf("活%d", i), Status: "已交报告", Report: "正常"})
	}
	p := cp.prompt()
	if strings.Contains(p, "「活5」") || !strings.Contains(p, "「活6」") || !strings.Contains(p, fmt.Sprintf("「活%d」", resumeMaxReports+5)) {
		t.Fatalf("应只列最后 %d 个子 Agent 的报告：\n%s", resumeMaxReports, p)
	}
	if !strings.Contains(p, "更早的 5 个子 Agent 的报告不列了") {
		t.Fatalf("应说明略去了几个：\n%s", p)
	}
}
