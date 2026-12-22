package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// 子 Agent 结束时，“标成结束”和“报告放进主管的收件箱”是同一刻（team.finishAgent）：中间不能有“没有子 Agent 在跑、
// 收件箱也是空的”这一段。CI 上 TestDemoModelReviewsBeforeAnswer 偶尔失败就是这一段：主管刚好在这时交复核，
// 复核员看不到最后一份报告；答复写出来以后报告才到，整份清掉重写。
// 测试在 finishAgent 推小字提示的时候（标成结束以后）看收件箱，改之前的代码在这里一定是空的。
func TestFinishedAgentReportQueuedAtOnce(t *testing.T) {
	for _, status := range []string{agentDone, agentError} {
		var tm *team
		gap := ""
		sink := func(e event.Event) {
			a, ok := e.Data.(event.Activity)
			if !ok || e.Type != event.TypeActivity || gap != "" {
				return
			}
			tm.mu.Lock()
			running, queued := tm.runningLocked(), len(tm.inbox)
			tm.mu.Unlock()
			if running == 0 && queued == 0 {
				gap = a.Title
			}
		}
		tm = newTeam(context.Background(), nil, ModelChoice{}, nil, nil, nil, nil, nil, NewTrace(nil), sink)
		sa := &subAgent{id: "A1", title: "查 db01", status: agentRunning, launchTitle: "派给「查 db01」",
			inbox: []agentMessage{{from: "A2", fromTitle: "查 web01", text: "web01 正常"}}}
		tm.agents = []*subAgent{sa}

		tm.finishAgent(sa, status, "db01 磁盘 80%", "")

		if gap != "" {
			t.Fatalf("%s：子 Agent 已经标成结束、报告还没进主管的收件箱（推“%s”时）", status, gap)
		}
		events := tm.takeEvents()
		if len(events) != 2 || events[0].kind != map[string]string{agentDone: "report", agentError: "error"}[status] ||
			events[1].kind != "message" || !strings.Contains(events[1].text, "web01 正常") {
			t.Fatalf("%s：收件箱应有报告和转来的消息：%+v", status, events)
		}
		select {
		case <-tm.wake:
		default:
			t.Fatalf("%s：放进收件箱以后应叫醒主管", status)
		}
	}
}

// 子 Agent 都干完了、但主管还有没看过的报告时交复核：先把报告交回去（这次不算复核），看完改好要点再交。
// 复核员要对着全部报告查，不能漏掉最后到的那份。
func TestReviewHandsBackUnreadReports(t *testing.T) {
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		return say(`{"ok": true}`)
	})
	in := teamInput(m, newHostTool(), NewLive())
	in.Team.Review = true
	tm := newTeam(context.Background(), nil, ModelChoice{}, nil, nil, nil, nil, nil, in.Trace, nil)
	sa := &subAgent{id: "A1", title: "查 db01", status: agentRunning}
	tm.agents = []*subAgent{sa}
	tm.finishAgent(sa, agentDone, "db01 磁盘 80%", "")
	rd := newReviewDesk(in, in.Model, nil, tm, newDesk(tm, in.Live, in.Trace, nil), nil)

	out, err := rd.check(context.Background(), []string{"db01 正常"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "这次不算复核") || !strings.Contains(out, "db01 磁盘 80%") {
		t.Fatalf("有没看过的报告时应先交回主管：%s", out)
	}
	if m.count("review") != 0 || rd.reviewed() != 0 {
		t.Fatalf("交回报告那次不该调用复核员、不算复核：%d %d", m.count("review"), rd.reviewed())
	}
	if len(tm.takeEvents()) != 0 {
		t.Fatal("交回去的报告应从收件箱取走，不再重复给主管")
	}
}
