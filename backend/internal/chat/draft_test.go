package chat

import (
	"context"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// 写到一半有人插话，草稿被隔成两段：之后清空草稿，两段都要去掉（以前只去掉后一段，刷新页面后前一段又冒出来）；插话留着。
func TestDraftResetDropsTextBeforeInterjection(t *testing.T) {
	lt := &liveTurn{subs: map[chan event.Event]bool{}}
	lt.publish(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: "结论：磁盘"}})
	lt.publish(event.Event{Type: event.TypeInterjection, Data: event.Interjection{}})
	lt.publish(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: "快满了"}})
	lt.publish(event.Event{Type: event.TypeDraftReset, Data: struct{}{}})
	lt.publish(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: "正式的答复"}})

	snapshot, _, unsubscribe, err := lt.subscribe("ops-li", true)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	text, interjections := "", 0
	for _, e := range snapshot {
		switch d := e.Data.(type) {
		case event.AnswerDelta:
			text += d.Text
		case event.Interjection:
			interjections++
		}
	}
	if text != "正式的答复" || interjections != 1 {
		t.Fatalf("补发的内容不对：%q，插话 %d 条", text, interjections)
	}
}

// 询问卡片回答以后要重新排队：排队时显示位置，轮到时发一次 0，页面才会收起“排队中”。不用排队时什么都不发。
func TestRequeueAfterCardClearsPosition(t *testing.T) {
	s := &Service{gate: newGate(1)}
	ctx := context.Background()
	release, _, err := s.gate.acquire(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	slot := &pauseSlot{release: release}
	positions := make(chan int, 8)
	pause := s.livePause(ctx, slot, func(e event.Event) { positions <- e.Data.(event.Queued).Position }, func() {})

	pause()() // 让出再领回来，没人抢：不排队
	if len(positions) != 0 {
		t.Fatalf("没排队不该发事件：%d", <-positions)
	}

	resume := pause()
	other, _, err := s.gate.acquire(ctx, nil) // 等卡片时名额被别的回答占了
	if err != nil {
		t.Fatal(err)
	}
	go resume()
	next := func() int {
		select {
		case p := <-positions:
			return p
		case <-time.After(5 * time.Second):
			t.Fatal("等不到排队事件")
			return -1
		}
	}
	if p := next(); p != 1 {
		t.Fatalf("应显示前面还有 1 个：%d", p)
	}
	other()
	if p := next(); p != 0 {
		t.Fatalf("轮到时应发 0：%d", p)
	}
}
