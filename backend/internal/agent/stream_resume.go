package agent

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// 模型输出到一半断了怎么办（流空闲超时、连接被重置等）。
//
// 建立请求时就失败的（限流、过载、等开始回应超时）由 llm 包当场重试；输出到一半断的没法“当场重试”：
// 前半段已经推给页面了。这里的做法是从断的地方接着问：本轮已经完成的工具调用和结果都留着（transcript），
// 带上它们重新开始一次 Agent 运行，模型从“已经查到这些”继续，查过的不会再查一遍。
// 页面上先清掉断掉的半段，显示“模型输出中断，几秒后重试（第 N 次）”。
//
// 重试次数和限流重试共用“设定 › 并发与重试”里的设置（llm.SetMaxRetries 同时设这里）。
// 重试完还是断：不让整轮白跑，有查询结果就整理一份阶段性答复（和“达到上限”同一套），
// 连这一步也失败，就把已经输出的文字原样保存，后面注明在哪里断的。

// streamRetryWaits 是每次接着问之前等多久（和 llm 包的限流重试一样递增）。
var streamRetryWaits = []time.Duration{3 * time.Second, 8 * time.Second, 20 * time.Second}

// streamRetryLimit 是输出中断后最多接着问几次（0～len(streamRetryWaits)）。
var streamRetryLimit atomic.Int32

func init() { streamRetryLimit.Store(int32(len(streamRetryWaits))) }

// SetStreamRetries 设置模型输出中断后最多接着问几次，超出范围的按边界算。立即生效。
func SetStreamRetries(n int) {
	n = max(0, min(n, len(streamRetryWaits)))
	streamRetryLimit.Store(int32(n))
}

// Resumable 由“可以接着问”的错误实现（例如 llm 包的流空闲超时）。
type Resumable interface {
	Resumable() bool
}

// resumableReason 判断模型输出中途的错误能不能接着问，能就返回给人看的原因，不能返回空。
// 用户点了停止（ctx 已取消）、token 上限之类的不能接着问。
func resumableReason(ctx context.Context, err error) string {
	if err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return ""
	}
	var r Resumable
	if errors.As(err, &r) && r.Resumable() {
		return "模型长时间没有输出"
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return "和模型服务的连接断了"
	}
	lower := strings.ToLower(err.Error())
	for _, s := range []string{"unexpected eof", "connection reset", "broken pipe", "stream error", "goaway", "internal_error"} {
		if strings.Contains(lower, s) {
			return "和模型服务的连接断了"
		}
	}
	return ""
}

// waitBeforeResume 等 d；回答被停止时提前返回 false。
func waitBeforeResume(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// brokenAnswer 是重试和整理阶段性答复都失败时保存的答复：已经输出的文字原样保留，后面注明断在哪里。
func brokenAnswer(partial string, err error) string {
	partial = strings.TrimRight(partial, " \n")
	note := "> 模型输出到这里中断了（" + errorReason(err) + "），自动重试后还是没能写完。以上是中断前已经写出的内容，可能不完整，可以接着追问。"
	if partial == "" {
		return ""
	}
	return partial + "\n\n" + note
}

// drainEvents 在后台读完一次已经放弃的 Agent 运行剩下的事件，让 Eino 里的协程顺利结束。
func drainEvents(next func() bool) {
	go func() {
		for next() {
		}
	}()
}

// contentOf 返回消息的正文，消息为空时返回空字符串。
func contentOf(msg *schema.Message) string {
	if msg == nil {
		return ""
	}
	return msg.Content
}

// Generate 调用一次模型、拿到完整答复再返回，给不需要逐字显示的后台调用用（记忆摘要、生成任务草稿等）。
//
// 打开了逐字输出（model.streaming）时内部仍按逐字输出调用再拼起来：这样才能按“多久没有新输出”判断卡没卡住
// （llm/stream_timeout.go）。不逐字输出时整段写完才有第一个字节，只能限制总时长，思考型模型写长一点就会超时。
func (r *Runner) Generate(ctx context.Context, m model.BaseChatModel, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	if !r.streaming {
		return m.Generate(ctx, input, opts...)
	}
	stream, err := m.Stream(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	var chunks []*schema.Message
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if chunk != nil {
			chunks = append(chunks, chunk)
		}
	}
	if len(chunks) == 0 {
		return nil, errors.New("模型没有返回内容")
	}
	return schema.ConcatMessages(chunks)
}
