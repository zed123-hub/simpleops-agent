package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// 演示模型也能把多 Agent 走一遍：问题里有“分头查”时派两个子 Agent、等报告、汇总；有“问我”时发卡片，卡片答了才收尾。
func TestDemoModelRunsTeam(t *testing.T) {
	ht := newHostTool()
	in := teamInput(NewDemoModel(), ht, NewLive())
	in.Question = "分头查一下服务器和 CPU"
	log := &sinkLog{}
	res, err := NewRunner(nil, false).Run(context.Background(), in, log.sink)
	if err != nil {
		t.Fatal(err)
	}
	if !res.TeamUsed || len(res.Agents) != 2 {
		t.Fatalf("演示模型应派两个子 Agent：team=%v agents=%+v answer=%q", res.TeamUsed, res.Agents, res.Answer)
	}
	if !strings.Contains(res.Answer, "两个子 Agent 都交了报告") {
		t.Fatalf("答复不对：%q", res.Answer)
	}
	if !hasActivity(log.activities(), "列了计划") {
		t.Fatalf("应列计划：%v", log.activities())
	}
}

// 演示模型发卡片：卡片答了才收尾。
func TestDemoModelAsksCard(t *testing.T) {
	ht := newHostTool()
	live := NewLive()
	in := teamInput(NewDemoModel(), ht, live)
	in.Question = "分头查一下服务器和 CPU，问我"
	done := make(chan *TurnResult, 1)
	go func() {
		res, err := NewRunner(nil, false).Run(context.Background(), in, (&sinkLog{}).sink)
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		cards := live.Cards()
		if len(cards) == 1 && cards[0].Status == CardWaiting {
			if _, err := live.AnswerCard(cards[0].ID, 0, "", "测试"); err != nil {
				t.Fatal(err)
			}
			break
		}
		select {
		case res := <-done:
			t.Fatalf("卡片没答就收尾了：%q", res.Answer)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("5 秒内没发出卡片")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case res := <-done:
		if !strings.Contains(res.Answer, "两个子 Agent 都交了报告") {
			t.Fatalf("答复不对：%q", res.Answer)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("卡片答了以后 5 秒内没收尾")
	}
}

// 演示模型开着复核时：收完报告、写答复前先交复核员（不收时再等一次报告），答复只写一次。
func TestDemoModelReviewsBeforeAnswer(t *testing.T) {
	ht := newHostTool()
	in := teamInput(NewDemoModel(), ht, NewLive())
	in.Question = "分头查一下服务器和 CPU"
	in.Team.Review = true
	log := &sinkLog{}
	res, err := NewRunner(nil, true).Run(context.Background(), in, log.sink)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Answer, "两个子 Agent 都交了报告") {
		t.Fatalf("答复不对：%q", res.Answer)
	}
	if a, ok := log.activities()["review"]; !ok || !strings.Contains(a.Status, "没发现问题") {
		t.Fatalf("写答复前应交复核员并通过：%+v", log.activities())
	}
	answering := false
	for _, e := range log.events {
		if e.Type == event.TypeAnswerDelta {
			answering = true
		}
		if e.Type == event.TypeDraftReset && answering {
			t.Fatal("答复开始出字以后不该被清掉重写")
		}
	}
}
