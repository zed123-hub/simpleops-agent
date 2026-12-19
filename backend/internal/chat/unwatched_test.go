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
	_, _, unsubscribe, err := lt.subscribe()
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
	if _, _, _, err := lt.subscribe(); err != nil || lt.unwatched(time.Minute) {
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
