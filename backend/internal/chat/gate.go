package chat

import (
	"context"
	"sync"
)

// gate 限制全局同时进行的回答数量，多出来的按先来后到排队。
//
// 为什么要限：每个回答都在调用模型。十个人同时提问就是十路模型请求，容易被模型厂商限流（HTTP 429），
// 演示虚拟机的内存也吃紧。网页提问、故障自动调查、记忆摘要都从这里领名额。
//
// 实现：名额用计数，排队的人每人一个 ready channel，按先来后到放进 waiting；
// 有人归还名额时，直接把名额交给排在最前面的人（关闭它的 ready），保证先来先得。
// 排队的位置变了就回调 onPosition，页面显示“前面还有 N 个”。
// 只在一个服务进程里有效：多个实例时每个实例各算各的（够用，限流的主要目的是保护本机和模型额度）。
type gate struct {
	mu      sync.Mutex
	limit   int
	running int
	waiting []*gateWaiter
}

type gateWaiter struct {
	ready      chan struct{}
	onPosition func(position int) // 前面还有几个（从 1 开始），不需要时为 nil
}

// newGate 创建名额为 limit 的 gate；limit <= 0 表示不限。
func newGate(limit int) *gate {
	return &gate{limit: limit}
}

// acquire 领一个名额，排队时阻塞，直到领到或者 ctx 被取消。领到后必须调用返回的 release 归还。
// queued 表示是否排过队（页面据此决定要不要显示“排队中”）。
func (g *gate) acquire(ctx context.Context, onPosition func(int)) (release func(), queued bool, err error) {
	g.mu.Lock()
	if g.limit <= 0 || (g.running < g.limit && len(g.waiting) == 0) {
		g.running++
		g.mu.Unlock()
		return g.releaseOnce(), false, nil
	}
	w := &gateWaiter{ready: make(chan struct{}), onPosition: onPosition}
	g.waiting = append(g.waiting, w)
	notify := g.positionsLocked()
	g.mu.Unlock()
	notify()

	select {
	case <-w.ready:
		return g.releaseOnce(), true, nil
	case <-ctx.Done():
		g.mu.Lock()
		select {
		case <-w.ready:
			// 刚好在取消的同时轮到了：名额已经算在我们头上，还回去。
			g.mu.Unlock()
			g.release()
		default:
			g.removeLocked(w)
			notify := g.positionsLocked()
			g.mu.Unlock()
			notify()
		}
		return nil, true, ctx.Err()
	}
}

// releaseOnce 包一层，保证同一个名额只归还一次。
func (g *gate) releaseOnce() func() {
	var once sync.Once
	return func() { once.Do(g.release) }
}

// release 归还名额：有人排队就直接交给排在最前面的人，否则名额数减一。
func (g *gate) release() {
	g.mu.Lock()
	// 名额调小后正在回答的可能比名额多：这时先减少正在回答的数量，不转交。
	if len(g.waiting) > 0 && (g.limit <= 0 || g.running <= g.limit) {
		next := g.waiting[0]
		g.waiting = g.waiting[1:]
		close(next.ready) // 名额直接转交，running 不变
		notify := g.positionsLocked()
		g.mu.Unlock()
		notify()
		return
	}
	g.running--
	g.mu.Unlock()
}

// removeLocked 把放弃排队的人从队列里拿掉。调用时要持有锁。
func (g *gate) removeLocked(w *gateWaiter) {
	for i, x := range g.waiting {
		if x == w {
			g.waiting = append(g.waiting[:i], g.waiting[i+1:]...)
			return
		}
	}
}

// positionsLocked 记下每个排队者现在的位置，返回一个在解锁后调用的通知函数（回调里可能写网络，不能拿着锁调）。
func (g *gate) positionsLocked() func() {
	type update struct {
		fn  func(int)
		pos int
	}
	updates := make([]update, 0, len(g.waiting))
	for i, w := range g.waiting {
		if w.onPosition != nil {
			updates = append(updates, update{w.onPosition, i + 1})
		}
	}
	return func() {
		for _, u := range updates {
			u.fn(u.pos)
		}
	}
}

// setLimit 改名额（管理员在“设定 › 并发与重试”里改，立即生效）。
// 调大时马上按先来后到放排队的人进来；调小时正在回答的不打断，等它们结束、正在回答的少于新名额后才放下一个。
func (g *gate) setLimit(limit int) {
	g.mu.Lock()
	g.limit = limit
	for len(g.waiting) > 0 && (g.limit <= 0 || g.running < g.limit) {
		next := g.waiting[0]
		g.waiting = g.waiting[1:]
		g.running++
		close(next.ready)
	}
	notify := g.positionsLocked()
	g.mu.Unlock()
	notify()
}

// stats 返回正在回答和排队的数量（测试、日志和设定页面用）。
func (g *gate) stats() (running, waiting int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.running, len(g.waiting)
}
