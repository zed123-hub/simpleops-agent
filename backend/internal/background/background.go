// Package background 登记服务里所有的后台 goroutine，服务停止时等它们收好尾再关数据库。
//
// 后台在跑的东西不少：网页回答、故障自动调查、任务和事件任务的处理器、任务调度、记忆压缩、附件清理、
// 联网资料缓存清理、发通知……它们收到“停止”以后还要写数据库：把回答存成“已中断”、把任务运行记成中断。
// 以前停服务时只等网页回答 5 秒，别的不等就关了数据库，这些收尾写不进去，运行记录会一直停在“运行中”。
//
// 现在的停止顺序（app.Run）：
//  1. 关掉监听，不再接新请求（已经在处理的请求接着处理）；
//  2. 取消服务的 context：所有后台 goroutine 收到停止，开始收尾，任务队列不再取新任务；
//  3. 等登记过的后台 goroutine 全部退出，最多等一段时间（默认 30 秒），超时就在日志里写出是谁没退出；
//  4. 最后才关 MCP 连接、知识库连接和数据库。
//
// 用法：后台 goroutine 一律用 Go(ctx, 名字, 函数) 启动，不直接写 go func()。
// 登记簿放在服务的 context 里（app.Run 用 WithGroup 放进去），所以各模块不用多传一个参数；
// ctx 里没有登记簿时（单元测试）就是普通的 go。
package background

import (
	"context"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Group 是后台 goroutine 的登记簿。零值可以直接用。
type Group struct {
	wg      sync.WaitGroup
	mu      sync.Mutex
	running map[string]int // 名字 → 还在跑的个数（等太久时写进日志）
}

type groupKey struct{}

// WithGroup 把登记簿放进 ctx，之后用这个 ctx（或它派生出来的）调用 Go 启动的 goroutine 都会登记。
func WithGroup(ctx context.Context, g *Group) context.Context {
	return context.WithValue(ctx, groupKey{}, g)
}

// Go 启动一个后台 goroutine 并登记。name 写进停服务时的日志，例如“任务调度”“网页回答 #12”。
// ctx 里没有登记簿时就是普通的 go。fn 应该在 ctx（或调用方自己的停止信号）结束后尽快返回。
func Go(ctx context.Context, name string, fn func()) {
	g, _ := ctx.Value(groupKey{}).(*Group)
	if g == nil {
		go fn()
		return
	}
	g.add(name)
	go func() {
		defer g.done(name)
		fn()
	}()
}

func (g *Group) add(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.running == nil {
		g.running = map[string]int{}
	}
	g.running[name]++
	g.wg.Add(1)
}

func (g *Group) done(name string) {
	g.mu.Lock()
	if g.running[name]--; g.running[name] <= 0 {
		delete(g.running, name)
	}
	g.mu.Unlock()
	g.wg.Done()
}

// Running 返回还在跑的 goroutine 的名字（同名的写“名字 ×N”），按名字排序。
func (g *Group) Running() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.running))
	for name, n := range g.running {
		if n > 1 {
			name += " ×" + strconv.Itoa(n)
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Wait 等登记过的 goroutine 全部退出，最多等 timeout。全部退出返回 true；
// 超时返回 false，并在日志里写出还没退出的（之后关数据库，它们的收尾可能写不进去）。
func (g *Group) Wait(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		g.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		log.Printf("警告：等了 %s 还有后台工作没有退出，不再等待：%s", timeout, strings.Join(g.Running(), "、"))
		return false
	}
}
