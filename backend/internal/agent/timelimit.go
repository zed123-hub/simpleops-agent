package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// 本文件是没人看着的一次运行（任务、故障自动调查、开发助手起草）的时长上限。
//
// 以前到点直接取消整轮：前面查了十分钟，结论是空的，token 也白花了。现在和轮数、token 上限一样给阶段性答复：
//   - 离上限还剩一小段（reserve）时停止继续查，用剩下的时间根据已经查到的结果写阶段性答复；
//   - 这时模型正在写最终答复就让它写完；
//   - 写答复最多可以超过上限 answerGrace，再久才真的掐断。掐断时已经写出来的留着，没写出来的由程序列出查到的结果。
//
// 本地模型跑得慢、不按 token 收钱，没有时长上限，跑得久时由 LocalNotice 提醒；轮数上限照常生效，它是没人看着时防止死循环的最后一道闸。

const (
	minTimeReserve = 20 * time.Second
	maxTimeReserve = 2 * time.Minute
	answerGrace    = 2 * time.Minute
	// answeringRunes 是一次输出写到多少字就当作在写最终答复（调工具之前的过渡话很少这么长）。
	answeringRunes = 120
)

// errTimeUp 是快到时长上限、停止继续查的原因（context.Cause）。
var errTimeUp = errors.New("快到时长上限")

// timeUpNote 接在写到一半、时间彻底用完的答复后面。
const timeUpNote = "\n\n> 写到这里时间用完了，后面没有写完。"

type timeLimitKey struct{}

// timeLimit 是一次运行的时长上限；limit 为 0 表示没有。
type timeLimit struct {
	limit  time.Duration
	stopAt time.Time // 到这个时间停止继续查
}

// WithTimeLimit 给一次运行加上时长上限 limit，Runner 快到点时停止继续查、写阶段性答复。
// 返回的 ctx 最晚在 limit + answerGrace 时超时。local 为 true（本地模型）或 limit <= 0 时不限时长，ctx 只随 parent 结束。
func WithTimeLimit(parent context.Context, limit time.Duration, local bool) (context.Context, context.CancelFunc) {
	if local || limit <= 0 {
		return context.WithCancel(parent)
	}
	// 留最后十分之一写答复，至少 20 秒、最多 2 分钟；上限特别短时留一半
	reserve := min(max(limit/10, minTimeReserve), maxTimeReserve, limit/2)
	ctx := context.WithValue(parent, timeLimitKey{}, timeLimit{limit: limit, stopAt: time.Now().Add(limit - reserve)})
	return context.WithTimeout(ctx, limit+answerGrace)
}

func timeLimitFrom(ctx context.Context) timeLimit {
	l, _ := ctx.Value(timeLimitKey{}).(timeLimit)
	return l
}

// reason 是写进答复开头“本轮查询已达到……”的说法。
func (l timeLimit) reason() string {
	if l.limit < time.Minute {
		return fmt.Sprintf("时长上限（%d 秒）", int(l.limit.Seconds()))
	}
	return fmt.Sprintf("时长上限（%d 分钟）", int(l.limit.Minutes()))
}

// runClock 看着一次运行的时间。没有时长上限时什么都不做。
type runClock struct {
	limited bool
	written atomic.Int64 // 模型这次输出已经写了多少字（这次输出是调工具、草稿被清空、开始等子 Agent 时归零）
}

// watch 开始计时：到 stopAt 时如果模型没在写最终答复，就用 errTimeUp 停掉这次运行。ctx 结束时计时随之结束。
func (l timeLimit) watch(ctx context.Context, stop context.CancelCauseFunc) *runClock {
	c := &runClock{limited: l.limit > 0}
	if !c.limited {
		return c
	}
	go func() {
		timer := time.NewTimer(time.Until(l.stopAt))
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			if c.written.Load() < answeringRunes {
				stop(errTimeUp)
				return
			}
			timer.Reset(time.Second) // 正在写最终答复：过一秒再看，写完了（运行结束）或者转去调工具了（归零）
		}
	}()
	return c
}

// follow 从推给页面的事件里数模型写了多少字。
func (c *runClock) follow(sink event.Sink) event.Sink {
	if !c.limited {
		return sink
	}
	return func(e event.Event) {
		switch e.Type {
		case event.TypeAnswerDelta:
			if d, ok := e.Data.(event.AnswerDelta); ok {
				c.count(d.Text)
			}
		case event.TypeDraftReset:
			c.idle()
		}
		sink(e)
	}
}

// count 记下模型又写了一段。攒着没推给页面的字（hold.go）由 Runner 直接交过来。
func (c *runClock) count(text string) { c.written.Add(int64(utf8.RuneCountInString(text))) }

// idle 表示现在没在写答复：刚才那段是调工具前的过渡话，或者写完了在等子 Agent。
func (c *runClock) idle() { c.written.Store(0) }

// up 判断这次运行是不是因为时间到了才停的（停止继续查，或者连写答复的时间也用完了）。
func (c *runClock) up(ctx context.Context) bool {
	return c.limited && ctx.Err() != nil && (errors.Is(context.Cause(ctx), errTimeUp) || timeUp(ctx))
}

// timeUp 判断有时长上限的运行是不是连写答复的时间也用完了。ctx 是 WithTimeLimit 返回的。
func timeUp(ctx context.Context) bool {
	return timeLimitFrom(ctx).limit > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded)
}

// writtenAnswer 取出掐断时已经写出来的答复；写得很短的多半是过渡话，不当答复。
func writtenAnswer(msg *schema.Message) string {
	text := strings.TrimSpace(contentOf(msg))
	if utf8.RuneCountInString(text) < answeringRunes {
		return ""
	}
	return text
}

// TimeLimitError 在一次运行因为时长上限失败时（例如一直在排队，没轮到就到点了）把原因说清楚；其他错误原样返回。
// ctx 是 WithTimeLimit 返回的。
func TimeLimitError(ctx context.Context, err error) error {
	var done *ExplainedError
	if err == nil || errors.As(err, &done) || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return err
	}
	return &ExplainedError{Reason: "到了" + timeLimitFrom(ctx).reason() + "，还没有查完", Advice: "可以把时长上限调大，或者过一会儿再运行", Cause: err}
}
