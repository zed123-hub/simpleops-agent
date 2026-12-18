package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// 模型调用的超时：按“多久没有动静”算，不按总时长算。
//
// 以前用 http.Client.Timeout，它限制的是整次调用的总时长，连读逐字输出的正文也算在里面。
// 思考型模型（GLM-5.3 等强制思考）查了很多资料再回答、本地模型用 CPU 慢慢写，总时长很容易超过两分钟，
// 答复写到一半就被掐断。运维场景不能因为日志长、答复长就超时，所以改成和 Codex 等工具一样的“流空闲超时”：
//
//   - 等第一段输出：从发出请求到收到第一段输出（响应头 + 正文的第一个字节；思考过程也算输出）。
//     模型要先读完整个上下文才开始输出，上下文越长越慢，本地模型尤其慢，所以单独给一个比较宽的上限
//     （model.timeout_seconds；本地模型至少 localCallTimeout）。不逐字输出时整个答复写完才有第一个字节，它就是整次调用的上限；
//   - 输出开始以后：每收到一段就重新计时，连续 model.stream_idle_timeout_seconds 没有任何新输出才算断了。
//     不限总时长：只要模型还在输出，写多久都等。
//
// 断了以后的处理不在这里：建立请求时就超时的，由 retry.go 自动重试；输出到一半断的，由 Agent 从断的地方接着问
// （agent/runner.go），重试几次还不行就保留已经输出的文字。用户随时可以点“停止”（请求的 context 被取消）。

// ErrModelIdle 表示模型在规定时间内没有任何输出，连接被主动断开。用 errors.Is 判断。
var ErrModelIdle = errors.New("模型长时间没有输出")

// idleError 说明是在哪个阶段、等了多久。
type idleError struct {
	phase string        // “开始回应”或“继续输出”
	wait  time.Duration // 等了多久
}

func (e *idleError) Error() string {
	return fmt.Sprintf("%s：等模型%s等了 %s，期间没有任何输出（思考过程也没有）", ErrModelIdle.Error(), e.phase, e.wait)
}

func (e *idleError) Unwrap() error { return ErrModelIdle }

// Resumable 实现 agent.Resumable：输出到一半停住的，Agent 可以带着已经查到的结果接着问。
func (e *idleError) Resumable() bool { return true }

// newModelHTTPClient 返回调模型用的 HTTP 客户端：不设总时长（Timeout 为 0），由 idleTransport 按动静判断。
// firstOutput 是等第一段输出的上限，idle 是输出开始以后两段输出之间的上限。
func newModelHTTPClient(firstOutput, idle time.Duration) *http.Client {
	base := http.DefaultTransport.(*http.Transport).Clone()
	// 建连接、TLS 握手本身很快，卡在这里多半是网络不通，不用等满“第一段输出”的时间
	base.TLSHandshakeTimeout = 15 * time.Second
	return &http.Client{Transport: &idleTransport{base: base, firstOutput: firstOutput, idle: idle}}
}

// idleTransport 给每个请求加两个计时：等第一段输出、两段输出之间。超时就取消这个请求。
type idleTransport struct {
	base        http.RoundTripper
	firstOutput time.Duration
	idle        time.Duration
}

func (t *idleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(req.Context())
	w := &watchdog{cancel: cancel}
	w.arm(t.firstOutput, "开始回应")

	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		w.stop()
		if cause := context.Cause(ctx); errors.Is(cause, ErrModelIdle) {
			err = cause
		}
		cancel(nil)
		return nil, err
	}
	// 响应头到了，但正文的第一个字节还没到：仍然按“开始回应”计时（有的服务先回响应头，读完上下文才开始输出）
	resp.Body = &idleBody{body: resp.Body, ctx: ctx, cancel: cancel, w: w, idle: t.idle}
	return resp, nil
}

// watchdog 是一个可以反复重新计时的定时器，到时间就以 idleError 取消请求。
type watchdog struct {
	mu     sync.Mutex
	timer  *time.Timer
	cancel context.CancelCauseFunc
}

// arm 重新开始计时：d 之后还没有再次 arm 或 stop，就取消请求。
func (w *watchdog) arm(d time.Duration, phase string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		w.timer.Stop()
	}
	cause := &idleError{phase: phase, wait: d}
	w.timer = time.AfterFunc(d, func() { w.cancel(cause) })
}

func (w *watchdog) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		w.timer.Stop()
	}
}

// idleBody 包住响应正文：每读到数据就重新计时。被 watchdog 取消时，把“读取被取消”换成说明原因的 idleError。
type idleBody struct {
	body   io.ReadCloser
	ctx    context.Context
	cancel context.CancelCauseFunc
	w      *watchdog
	idle   time.Duration
}

func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if n > 0 {
		b.w.arm(b.idle, "继续输出")
	}
	if err != nil && err != io.EOF {
		if cause := context.Cause(b.ctx); errors.Is(cause, ErrModelIdle) {
			return n, cause
		}
	}
	return n, err
}

func (b *idleBody) Close() error {
	b.w.stop()
	err := b.body.Close()
	b.cancel(nil)
	return err
}
