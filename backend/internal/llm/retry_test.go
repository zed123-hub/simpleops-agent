package llm

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
)

func TestTransientReason(t *testing.T) {
	cases := map[string]bool{
		"error, status code: 429, message: Rate limit reached": true,
		"HTTP 503 Service Unavailable":                         true,
		"Overloaded":                                           true,
		"status code: 401, invalid api key":                    false,
		"status code: 400, reasoning_effort not supported":     false,
	}
	for msg, want := range cases {
		if got := transientReason(errors.New(msg)) != ""; got != want {
			t.Errorf("%q：期望 %v，得到 %v", msg, want, got)
		}
	}
}

// 限流时等一会儿重试，重试前通知调用方；成功后不再重试。
func TestRetryTransient(t *testing.T) {
	old := retryWaits
	retryWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	defer func() { retryWaits = old }()

	var notices []int
	ctx := agent.WithRetryNotice(context.Background(), func(attempt int, _ time.Duration, reason string) {
		notices = append(notices, attempt)
	})
	calls := 0
	err := retryTransient(ctx, errors.New("429 too many requests"), func() error {
		calls++
		if calls < 2 {
			return errors.New("429 too many requests")
		}
		return nil
	})
	if err != nil || calls != 2 || len(notices) != 2 {
		t.Fatalf("应重试到成功为止：err=%v calls=%d notices=%v", err, calls, notices)
	}

	// 管理员把重试次数改成 1：只重试一次；改成 0：不重试。
	defer SetMaxRetries(len(retryWaits))
	SetMaxRetries(1)
	calls = 0
	err = retryTransient(ctx, errors.New("503 service unavailable"), func() error { calls++; return errors.New("503 service unavailable") })
	if err == nil || calls != 1 {
		t.Fatalf("重试次数为 1 时应只重试一次：err=%v calls=%d", err, calls)
	}
	SetMaxRetries(0)
	calls = 0
	_ = retryTransient(ctx, errors.New("429 too many requests"), func() error { calls++; return nil })
	if calls != 0 {
		t.Fatalf("重试次数为 0 时不应重试：calls=%d", calls)
	}
	SetMaxRetries(9) // 超出范围按 3 算
	if maxRetries.Load() != 3 {
		t.Fatalf("超出范围应按 3 算，实际 %d", maxRetries.Load())
	}
	SetMaxRetries(len(retryWaits))

	// 不是“暂时的”错误：不重试。
	calls = 0
	err = retryTransient(ctx, errors.New("401 unauthorized"), func() error { calls++; return nil })
	if err == nil || calls != 0 {
		t.Fatalf("鉴权错误不应重试：err=%v calls=%d", err, calls)
	}
}
