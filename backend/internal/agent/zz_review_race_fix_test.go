package agent

// 独立安全审查写的反例测试（照“应该怎样”写）。
// 是概率性的压力测试：修好之前本机 20 万次里分别碰到 10 次、2 次；把 desk.outstanding 的判断顺序改成
// “先看在跑的子 Agent、再看等回答的卡片、最后看收件箱”以后，逻辑上不会再碰到，两条都通过。
// 收进仓库时次数从 20 万降到 recheckRounds（CI 跑 -race，20 万次要一分多钟）；-short 时跳过。

import (
	"context"
	"sync"
	"testing"
)

const recheckRounds = 50000

// 答复写完时判断“还有没有没了结的事”（runner 里 desk.outstanding）：子 Agent 正好在这时交报告，不能判成“没有了”。
// outstanding 先看收件箱、后看在跑的子 Agent：看收件箱时报告还没进来，看子 Agent 时它已经结束，两头都落空，
// 这一轮就结束了，最后那份报告留在收件箱里没人收（只把 finishAgent 合成一步，窗口变小了，但没合上）。
func TestRecheckOutstandingWhileAgentFinishes(t *testing.T) {
	if testing.Short() {
		t.Skip("压力测试")
	}
	hits := 0
	for i := 0; i < recheckRounds; i++ {
		tm := newTeam(context.Background(), nil, ModelChoice{}, nil, nil, nil, nil, nil, NewTrace(nil), nil)
		sa := &subAgent{id: "A1", title: "查 db01", status: agentRunning}
		tm.agents = []*subAgent{sa}
		d := newDesk(tm, NewLive(), NewTrace(nil), nil)
		var wg sync.WaitGroup
		var got bool
		wg.Add(2)
		go func() { defer wg.Done(); tm.finishAgent(sa, agentDone, "db01 正常", "") }()
		go func() { defer wg.Done(); got = d.outstanding() }()
		wg.Wait()
		if !got {
			hits++
		}
	}
	if hits > 0 {
		t.Fatalf("%d 次里有 %d 次：子 Agent 正好交报告时判成“没有没了结的事”，报告留在收件箱里没人收", recheckRounds, hits)
	}
}

// 同一个顺序问题在卡片上（rc.18 就有）：卡片正好在这时被回答（AnswerCard 同一把锁里改状态、放进待收），
// outstanding 先看待收（还没有）、后看等回答的卡片（已经答了），回答留着没人收。
func TestRecheckOutstandingWhileCardAnswered(t *testing.T) {
	if testing.Short() {
		t.Skip("压力测试")
	}
	hits := 0
	for i := 0; i < recheckRounds; i++ {
		live := NewLive()
		c, err := live.addCard("先查哪个？", []string{"db01", "web01"}, 0, "")
		if err != nil {
			t.Fatal(err)
		}
		d := newDesk(nil, live, NewTrace(nil), nil)
		var wg sync.WaitGroup
		var got bool
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = live.AnswerCard(c.ID, 0, "", "admin") }()
		go func() { defer wg.Done(); got = d.outstanding() }()
		wg.Wait()
		if !got {
			hits++
		}
	}
	if hits > 0 {
		t.Fatalf("%d 次里有 %d 次：卡片正好被回答时判成“没有没了结的事”，回答留着没人收", recheckRounds, hits)
	}
}
