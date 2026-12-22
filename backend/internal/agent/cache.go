package agent

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// 本文件是一轮回答里共用的“查询缓存”：同一轮里有人（主管或任何一个子 Agent）已经用同样的参数查过，
// 直接拿那次的结果，不再执行、不再花钱，证据编号也还是那一条（设计“所有 Agent 共用的东西”）。
//
// 续查（设计：到上限后调高要接着查，不重查，见 resume.go）也用它：上一段调查查过的，开头就放进缓存，
// 这一段再用同样的参数查，直接给上一段的结果（结果里说明“上一段已经查过”）。
//
// 只在多 Agent 或续查时启用；单 Agent、不续查时和 rc.17 一样每次都执行（那时连续 3 次相同调用由 repeat.go 拦）。
//
// 这一轮自己查到的结果只在 cacheFreshFor 之内复用：一轮可能停着等询问卡片很久（最多 24 小时），
// 回来以后“现在的 CPU”“最近 15 分钟的日志”这类查询要重新查。续查放进来的上一段结果不过期（用户要接着查、不重查），
// 结果的来历写在运行记录里。

// cacheFreshFor 是这一轮查到的结果能复用多久（测试里会调短）。
var cacheFreshFor = 10 * time.Minute

// uncachedTools 是不进缓存的工具：它们改的是这一轮的状态（加载工具说明、加载技能）或者会写东西（记一笔），
// 查的东西会被这一轮自己改掉（查记忆：记一笔以后就变了），每次都要真的执行。
var uncachedTools = map[string]bool{
	tools.NameLoadTools:    true,
	tools.NameLoadSkill:    true,
	tools.NameNoteMemory:   true,
	tools.NameSearchMemory: true,
}

// queryCache 是“工具名 + 规范化以后的参数 → 结果”。并发安全；同一个键同时被两个 Agent 查时，后来的等先来的查完。
type queryCache struct {
	mu      sync.Mutex
	entries map[string]*cacheEntry
	hits    int
}

type cacheEntry struct {
	ready  chan struct{}
	result string
	err    error
	note   string    // 这条结果是从哪来的（例如“上一段调查已经查过”），命中时写进运行记录
	seeded bool      // 续查时放进来的上一段结果：不过期
	done   time.Time // 这一轮查完的时间（seeded 为 false 时用来判断过没过期）
}

// stale 判断一条已经查完的结果是不是太旧、该重查了。调用方持有锁。
func (e *cacheEntry) stale() bool {
	if e.seeded {
		return false
	}
	select {
	case <-e.ready:
		return time.Since(e.done) > cacheFreshFor
	default:
		return false // 还在查：等它查完
	}
}

// errQueryCrashed 表示执行查询的工具中途崩溃了，在等同一个查询的人要自己重新查。
var errQueryCrashed = errors.New("查询中途崩溃")

func newQueryCache() *queryCache { return &queryCache{entries: map[string]*cacheEntry{}} }

func cacheKey(name, arguments string) string { return name + "\x00" + canonicalArguments(arguments) }

// seed 预先放进一条结果（续查时放上一段查过的）。
func (c *queryCache) seed(name, arguments, result, note string) {
	if c == nil {
		return
	}
	e := &cacheEntry{ready: make(chan struct{}), result: result, note: note, seeded: true}
	close(e.ready)
	c.mu.Lock()
	c.entries[cacheKey(name, arguments)] = e
	c.mu.Unlock()
}

// Hits 返回命中了几次。
func (c *queryCache) Hits() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits
}

// do 查缓存，没有就执行 run 并存下来。返回结果和这条结果的来历（命中时不为空）。
func (c *queryCache) do(ctx context.Context, name, arguments string, run func() (string, error)) (string, string, error) {
	key := cacheKey(name, arguments)
	c.mu.Lock()
	if e, ok := c.entries[key]; ok && !e.stale() {
		c.hits++
		c.mu.Unlock()
		select {
		case <-e.ready:
		case <-ctx.Done():
			return "", "", ctx.Err()
		}
		if e.err == nil && cacheable(e.result) {
			note := e.note
			if note == "" {
				note = "同一轮里已经用同样的参数查过，直接用了那次的结果"
			}
			return e.result, note, nil
		}
		// 上次失败了：这次重新查（下面接着走执行的路）
		c.mu.Lock()
		c.hits--
	}
	e := &cacheEntry{ready: make(chan struct{})}
	c.entries[key] = e
	c.mu.Unlock()
	e.err = errQueryCrashed // run 中途崩溃（panic）时留着这个：下面照样放行在等的人、把这一条删掉，崩溃继续往外抛
	defer func() {
		e.done = time.Now()
		close(e.ready)
		if e.err != nil || !cacheable(e.result) {
			c.mu.Lock()
			if c.entries[key] == e {
				delete(c.entries, key)
			}
			c.mu.Unlock()
		}
	}()
	e.result, e.err = run()
	return e.result, "", e.err
}

// cacheable 判断一次结果能不能给别人复用：查成功了、或者确实没数据的才复用；出错、被拒绝、被停止的不复用（换个人再查可能就成了）。
func cacheable(result string) bool {
	var out tools.Output
	if json.Unmarshal([]byte(result), &out) != nil {
		return true // 不是统一格式的结果（不会出现），照样复用
	}
	return out.Status == string(evidence.StatusOK) || out.Status == string(evidence.StatusEmpty)
}

// cachedTool 是套了缓存的工具。
type cachedTool struct {
	tool.InvokableTool
	name  string
	cache *queryCache
	// onHit 在命中缓存时调用（运行记录里记一笔），可以为 nil
	onHit func(ctx context.Context, name, arguments, note string)
}

func (t *cachedTool) Info(ctx context.Context) (*schema.ToolInfo, error) {
	return t.InvokableTool.Info(ctx)
}

func (t *cachedTool) InvokableRun(ctx context.Context, arguments string, opts ...tool.Option) (string, error) {
	result, note, err := t.cache.do(ctx, t.name, arguments, func() (string, error) {
		return t.InvokableTool.InvokableRun(ctx, arguments, opts...)
	})
	if note != "" && t.onHit != nil {
		t.onHit(ctx, t.name, arguments, note)
	}
	return result, err
}

// withCache 给一组工具套上同一份缓存（不进缓存的工具、拿不到名字的工具原样保留）。cache 为 nil 时原样返回。
func withCache(ctx context.Context, list []tool.BaseTool, cache *queryCache,
	onHit func(ctx context.Context, name, arguments, note string)) []tool.BaseTool {
	if cache == nil {
		return list
	}
	out := make([]tool.BaseTool, len(list))
	for i, bt := range list {
		out[i] = bt
		invokable, ok := bt.(tool.InvokableTool)
		if !ok {
			continue
		}
		info, err := bt.Info(ctx)
		if err != nil || info == nil || uncachedTools[info.Name] {
			continue
		}
		out[i] = &cachedTool{InvokableTool: invokable, name: info.Name, cache: cache, onHit: onHit}
	}
	return out
}
