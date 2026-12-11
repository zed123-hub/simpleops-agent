package access

import (
	"sync"
	"time"
)

// loginLimiter 限制试密码：同一个“用户名 + 来源地址”在 15 分钟内输错 5 次，锁 5 分钟。
// 只记在内存里（重启清零），够防住随手猜默认密码和简单的脚本爆破。
type loginLimiter struct {
	mu    sync.Mutex
	fails map[string]*failRecord
	now   func() time.Time
}

type failRecord struct {
	count       int
	first       time.Time
	lockedUntil time.Time
}

const (
	maxLoginFails   = 5
	loginFailWindow = 15 * time.Minute
	loginLockFor    = 5 * time.Minute
	maxTrackedKeys  = 10000 // 记录太多时清理过期的，防止内存无限增长
)

func newLoginLimiter(now func() time.Time) *loginLimiter {
	return &loginLimiter{fails: map[string]*failRecord{}, now: now}
}

// wait 返回还要等多久才能再试（0 表示可以试）。
func (l *loginLimiter) wait(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.fails[key]
	if r == nil {
		return 0
	}
	if left := r.lockedUntil.Sub(l.now()); left > 0 {
		return left
	}
	return 0
}

// fail 记一次输错，返回这次是否触发了锁定。
func (l *loginLimiter) fail(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.fails) > maxTrackedKeys {
		for k, r := range l.fails {
			if now.Sub(r.first) > loginFailWindow && now.After(r.lockedUntil) {
				delete(l.fails, k)
			}
		}
	}
	r := l.fails[key]
	if r == nil || now.Sub(r.first) > loginFailWindow {
		r = &failRecord{first: now}
		l.fails[key] = r
	}
	r.count++
	if r.count >= maxLoginFails {
		r.lockedUntil = now.Add(loginLockFor)
		r.count, r.first = 0, now
		return true
	}
	return false
}

// reset 登录成功后清掉记录。
func (l *loginLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, key)
}
