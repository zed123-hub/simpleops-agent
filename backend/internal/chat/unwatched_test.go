package chat

import (
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// “没人看着”的判断：有页面在看就不算；最后一个页面断开超过宽限时间才算；又有人打开看就又不算了。
func TestLiveTurnUnwatched(t *testing.T) {
	lt := &liveTurn{subs: map[chan event.Event]bool{}, lastWatched: time.Now()}
	if lt.unwatched(time.Minute) {
		t.Fatal("刚开始回答（提问的页面还开着）不算没人看着")
	}
	_, _, unsubscribe, err := lt.subscribe("ops-li", true)
	if err != nil {
		t.Fatal(err)
	}
	lt.lastWatched = time.Now().Add(-time.Hour)
	if lt.unwatched(time.Minute) {
		t.Fatal("有页面订阅着进度，不算没人看着")
	}
	unsubscribe()
	if lt.unwatched(time.Minute) {
		t.Fatal("页面刚断开（刷新、切会话）还在宽限时间里，不算没人看着")
	}
	lt.mu.Lock()
	lt.lastWatched = time.Now().Add(-2 * time.Minute)
	lt.mu.Unlock()
	if !lt.unwatched(time.Minute) {
		t.Fatal("最后一个页面断开超过宽限时间，算没人看着")
	}
	if _, _, _, err := lt.subscribe("ops-li", true); err != nil || lt.unwatched(time.Minute) {
		t.Fatalf("又有人打开看，就不算没人看着了：%v", err)
	}
}

// 网页回答的上限：配了页面关掉后的上限时，上限挂在“没人看着”上；没配时照旧。
func TestWebLimits(t *testing.T) {
	lt := &liveTurn{subs: map[chan event.Event]bool{}, lastWatched: time.Now().Add(-time.Hour)}

	s := &Service{opts: Options{Unwatched: agent.Limits{MaxIterations: 50, MaxTokens: 300000}}}
	got := s.webLimits(lt)
	if got.MaxIterations != 50 || got.MaxTokens != 300000 || got.Unattended == nil || !got.Unattended() {
		t.Fatalf("页面关掉后应按无人值守的上限：%+v", got)
	}
	if got.AlwaysUnattended() {
		t.Fatal("网页回答不是一直没人看着的那种")
	}

	s = &Service{}
	if got := s.webLimits(lt); got.Unattended != nil || got.MaxIterations != 0 || got.MaxTokens != 0 {
		t.Fatalf("没配页面关掉后的上限：照旧不限：%+v", got)
	}

	// 对话服务本身就是“没人看着”的（例如别的入口建的服务带了固定上限）：用固定的，不挂在页面上。
	s = &Service{limits: agent.Limits{MaxIterations: 12, MaxTokens: 80000}, opts: Options{Unwatched: agent.Limits{MaxIterations: 50}}}
	if got := s.webLimits(lt); got.Unattended != nil || got.MaxIterations != 12 {
		t.Fatalf("固定上限优先：%+v", got)
	}
}

// 子 Agent 的上限跟着“有没有人看着”走（有人看着时不限步数、消息条数和派活批数）：
// 网页回答给 agent 一个判断，页面开着时是 true，关掉超过宽限时间变 false，又有人打开看变回 true；
// 任务、故障自动调查从头到尾没人看着，不给（子 Agent 一直按上限）。
func TestTeamWatchedFollowsPage(t *testing.T) {
	if teamWatched(&liveTurn{subs: map[chan event.Event]bool{}, lastWatched: time.Now()}, true) != nil {
		t.Fatal("任务、故障自动调查不该有“有人看着”，子 Agent 要一直按上限")
	}
	lt := &liveTurn{subs: map[chan event.Event]bool{}, lastWatched: time.Now()}
	watched := teamWatched(lt, false)
	if watched == nil || !watched() {
		t.Fatal("网页回答刚开始（提问的页面开着）算有人看着")
	}
	lt.mu.Lock()
	lt.lastWatched = time.Now().Add(-2 * unwatchedGrace)
	lt.mu.Unlock()
	if watched() {
		t.Fatal("页面关掉超过宽限时间，子 Agent 的上限要生效")
	}
	if _, _, _, err := lt.subscribe("ops-li", true); err != nil || !watched() {
		t.Fatalf("又有人打开看，上限又不生效：%v", err)
	}
}

// 只有能停止这一轮的人（提问人）在看才算“有人看着”：共享会话里同事开着页面停不了它，
// 不能因为他开着页面，主管和子 Agent 的上限就一直不生效。
func TestOnlyStopperCountsAsWatching(t *testing.T) {
	lt := &liveTurn{subs: map[chan event.Event]bool{}, lastWatched: time.Now().Add(-time.Hour)}
	_, _, leave, err := lt.subscribe("ops-wang", false)
	if err != nil {
		t.Fatal(err)
	}
	if !lt.unwatched(time.Minute) {
		t.Fatal("只有停不了这一轮的同事在看，算没人看着")
	}
	_, _, unsubscribe, err := lt.subscribe("ops-li", true)
	if err != nil || lt.unwatched(time.Minute) {
		t.Fatalf("提问人在看，算有人看着：%v", err)
	}
	unsubscribe()
	if lt.unwatched(time.Minute) {
		t.Fatal("提问人刚断开（刷新），同事还开着也要从这时起算宽限时间")
	}
	lt.mu.Lock()
	lt.lastWatched = time.Now().Add(-2 * time.Minute)
	lt.mu.Unlock()
	if !lt.unwatched(time.Minute) {
		t.Fatal("提问人断开超过宽限时间，只剩同事在看，算没人看着")
	}
	leave()
	lt.mu.Lock()
	since := lt.lastWatched
	lt.mu.Unlock()
	if time.Since(since) < time.Minute {
		t.Fatal("停不了这一轮的人断开，不该重新起算宽限时间")
	}
}
