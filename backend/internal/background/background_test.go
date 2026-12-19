package background

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 停服务时等登记过的后台工作收好尾：取消以后它们写完收尾才退出，Wait 要等到这时候。
func TestWaitForFinishers(t *testing.T) {
	var g Group
	ctx, cancel := context.WithCancel(WithGroup(context.Background(), &g))
	var finished atomic.Int32
	for i := 0; i < 3; i++ {
		Go(ctx, "任务处理器", func() {
			<-ctx.Done()
			time.Sleep(50 * time.Millisecond) // 收尾：把运行记成“中断”
			finished.Add(1)
		})
	}
	if got := strings.Join(g.Running(), ","); got != "任务处理器 ×3" {
		t.Fatalf("应列出还在跑的：%q", got)
	}
	cancel()
	if !g.Wait(5 * time.Second) {
		t.Fatal("都能收尾，Wait 应返回 true")
	}
	if finished.Load() != 3 || len(g.Running()) != 0 {
		t.Fatalf("Wait 返回时收尾应都做完了：%d 个，还在跑 %v", finished.Load(), g.Running())
	}
}

// 有后台工作卡住时最多等 timeout，不能让服务永远停不下来。
func TestWaitGivesUp(t *testing.T) {
	var g Group
	ctx := WithGroup(context.Background(), &g)
	block := make(chan struct{})
	defer close(block)
	Go(ctx, "卡住的工作", func() { <-block })
	start := time.Now()
	if g.Wait(100 * time.Millisecond) {
		t.Fatal("有工作卡住时 Wait 应返回 false")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("超时后应马上返回")
	}
	if got := g.Running(); len(got) != 1 || got[0] != "卡住的工作" {
		t.Fatalf("应能看出是谁卡住：%v", got)
	}
}

// ctx 里没有登记簿（单元测试里）就是普通的 go。
func TestGoWithoutGroup(t *testing.T) {
	done := make(chan struct{})
	Go(context.Background(), "随便", func() { close(done) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("没有登记簿时也要照常运行")
	}
}
