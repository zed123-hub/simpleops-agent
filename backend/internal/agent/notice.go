package agent

import (
	"fmt"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// 本文件是“本地模型跑得久、用得多时提醒”。
//
// 本地模型跑在自己的机器上，不按 token 收钱，所以没人看着时也不限 token（见 Limits）。
// 但一次回答跑了很久、用了很多 token，多半是问题太大或者模型绕圈子了，值得让人知道：
// 过了提醒线推一条 notice 事件（页面上显示），答完后在答复末尾附一句（故障页、任务记录、通知里都能看到）。
// 只提醒一次，不打断。

// LocalNotice 是本地模型的提醒线：一次回答跑了 After 这么久，或者用了 Tokens 这么多 token，就提醒。0 表示不看这一项。
type LocalNotice struct {
	After  time.Duration
	Tokens int
}

// noticeWatch 盯着一次回答的时长和用量。只在跑回答的那个 goroutine 里用，不用加锁。
type noticeWatch struct {
	rule    LocalNotice
	started time.Time
	text    string // 过了提醒线以后的提醒文字，空表示还没过
}

// newNoticeWatch 返回本次回答的提醒器；不是本地模型、或者没设提醒线时返回 nil（nil 的方法什么都不做）。
func newNoticeWatch(rule LocalNotice, local bool) *noticeWatch {
	if !local || (rule.After <= 0 && rule.Tokens <= 0) {
		return nil
	}
	return &noticeWatch{rule: rule, started: time.Now()}
}

// check 看过没过提醒线，第一次过线时推一条 notice 事件。
func (w *noticeWatch) check(spent Usage, sink event.Sink) {
	if w == nil || w.text != "" {
		return
	}
	elapsed := time.Since(w.started)
	overTime := w.rule.After > 0 && elapsed >= w.rule.After
	overTokens := w.rule.Tokens > 0 && spent.Total() >= w.rule.Tokens
	if !overTime && !overTokens {
		return
	}
	w.text = fmt.Sprintf("提醒：这次回答用的是本地模型，已经跑了 %s、用了 %d token（提醒线是 %s）。"+
		"本地模型不限 token，没有因此中断；嫌慢可以停止，或者把问题拆小一点再问。",
		roundDuration(elapsed), spent.Total(), w.rule.describe())
	sink(event.Event{Type: event.TypeNotice, Data: event.Notice{Text: w.text}})
}

// result 返回要附在答复末尾的提醒，没过提醒线时为空。
func (w *noticeWatch) result() string {
	if w == nil {
		return ""
	}
	return w.text
}

// describe 把提醒线写成“10 分钟或 1000000 token”。
func (n LocalNotice) describe() string {
	switch {
	case n.After > 0 && n.Tokens > 0:
		return fmt.Sprintf("%s或 %d token", roundDuration(n.After), n.Tokens)
	case n.After > 0:
		return roundDuration(n.After)
	default:
		return fmt.Sprintf("%d token", n.Tokens)
	}
}

// roundDuration 把时长写成“12 分钟”“45 秒”。
func roundDuration(d time.Duration) string {
	if d >= time.Minute {
		return fmt.Sprintf("%d 分钟", int(d/time.Minute))
	}
	return fmt.Sprintf("%d 秒", int(d/time.Second))
}
