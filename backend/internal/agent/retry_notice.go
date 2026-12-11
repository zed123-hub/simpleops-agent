package agent

import (
	"context"
	"time"
)

// 模型被限流（HTTP 429）、服务繁忙时，llm 包会等一会儿自动重试。
// 重试前通过 context 里的回调通知调用方，页面上就能显示“模型繁忙，5 秒后第 1 次重试”，而不是干等。

type retryNoticeKey struct{}

// RetryNotice 是重试提醒的回调：第几次重试、等多久、原因。
type RetryNotice func(attempt int, wait time.Duration, reason string)

// WithRetryNotice 把重试提醒的回调放进 context。
func WithRetryNotice(ctx context.Context, fn RetryNotice) context.Context {
	return context.WithValue(ctx, retryNoticeKey{}, fn)
}

// RetryNoticeFrom 取出 context 里的重试提醒回调，没有时返回 nil。
func RetryNoticeFrom(ctx context.Context) RetryNotice {
	fn, _ := ctx.Value(retryNoticeKey{}).(RetryNotice)
	return fn
}
