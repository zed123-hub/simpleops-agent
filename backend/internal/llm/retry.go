package llm

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
)

// 模型服务暂时忙不过来时自动等一会儿再试，不让一次限流就把整个回答搞失败。
//
// 什么算“暂时”：HTTP 429（限流、额度用得太快），502 / 503 / 504 / 529（服务过载、网关超时），
// 以及等模型开始回应超时（ErrModelIdle，见 stream_timeout.go）。
// 其它错误（地址、key、参数不对）重试也没用，交给兼容适配（compat.go）或直接报给用户。
// 只有“建立请求时就报错”的才重试；流式输出到一半出错不重试（已经推给页面的文字没法收回）。
//
// 等待时间按 3 秒、8 秒、20 秒递增，最多重试 3 次（管理员可以在“设定 › 并发与重试”里改成 0～3 次）；
// 回答被停止时立即放弃。
// 每次重试前通过 context 里的回调（agent.RetryNoticeFrom）通知页面。

// retryWaits 是每次重试前等多久。
var retryWaits = []time.Duration{3 * time.Second, 8 * time.Second, 20 * time.Second}

// maxRetries 是最多重试几次（0～len(retryWaits)），整个进程共用，由 SetMaxRetries 改。
var maxRetries atomic.Int32

func init() { maxRetries.Store(int32(len(retryWaits))) }

// SetMaxRetries 设置模型暂时出错时最多重试几次，超出范围的按边界算。立即生效。
// 模型输出到一半断了、Agent 接着问的次数用同一个设置（agent.SetStreamRetries）。
func SetMaxRetries(n int) {
	n = max(0, min(n, len(retryWaits)))
	maxRetries.Store(int32(n))
	agent.SetStreamRetries(n)
}

// transientReason 判断一个错误是不是“暂时的”，是就返回给人看的原因，不是返回空。
func transientReason(err error) string {
	if err == nil {
		return ""
	}
	// 等模型开始回应超时（stream_timeout.go）：多半是服务那边排队或卡住，重新发一次通常就好了
	if errors.Is(err, ErrModelIdle) {
		return "模型长时间没有回应"
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "429") || strings.Contains(lower, "rate limit") || strings.Contains(lower, "too many requests"):
		return "模型服务限流（HTTP 429）"
	case strings.Contains(lower, "529") || strings.Contains(lower, "overloaded"):
		return "模型服务过载"
	case strings.Contains(lower, "503") || strings.Contains(lower, "service unavailable"):
		return "模型服务暂时不可用（HTTP 503）"
	case strings.Contains(lower, "502") || strings.Contains(lower, "bad gateway"),
		strings.Contains(lower, "504") || strings.Contains(lower, "gateway timeout"):
		return "模型服务网关出错"
	}
	return ""
}

// retryTransient 在 call 报“暂时的”错误时等一会儿重试。返回最后一次的错误。
func retryTransient(ctx context.Context, err error, call func() error) error {
	for attempt, wait := range retryWaits[:maxRetries.Load()] {
		reason := transientReason(err)
		if reason == "" || ctx.Err() != nil {
			return err
		}
		if notice := agent.RetryNoticeFrom(ctx); notice != nil {
			notice(attempt+1, wait, reason)
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		err = call()
		if err == nil {
			return nil
		}
	}
	return err
}
