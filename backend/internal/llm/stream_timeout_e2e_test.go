package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/schema"
)

// chunkServer 模拟兼容 OpenAI 的逐字输出接口：先写 thinking 段思考过程、再写 answer 段正文，每段间隔 gap；
// stallAfter > 0 时写完这么多段以后停住不动（模拟服务卡住）。
func chunkServer(t *testing.T, thinking, answer int, gap time.Duration, stallAfter int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		send := func(delta string) {
			fmt.Fprintf(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":%s}]}\n\n", delta)
			w.(http.Flusher).Flush()
		}
		for i := 0; i < thinking+answer; i++ {
			if stallAfter > 0 && i == stallAfter {
				<-r.Context().Done()
				return
			}
			select {
			case <-time.After(gap):
			case <-r.Context().Done():
				return
			}
			if i < thinking {
				send(`{"role":"assistant","reasoning_content":"想"}`)
			} else {
				send(`{"content":"答"}`)
			}
		}
		_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\ndata: [DONE]\n\n")
		w.(http.Flusher).Flush()
	}))
	t.Cleanup(srv.Close)
	return srv
}

func streamText(t *testing.T, srv *httptest.Server, firstOutput, idle time.Duration) (*schema.Message, error) {
	t.Helper()
	m, err := openai.NewChatModel(context.Background(), &openai.ChatModelConfig{
		BaseURL: srv.URL, APIKey: "k", Model: "m", HTTPClient: newModelHTTPClient(firstOutput, idle)})
	if err != nil {
		t.Fatal(err)
	}
	sr, err := m.Stream(context.Background(), []*schema.Message{schema.UserMessage("hi")})
	if err != nil {
		return nil, err
	}
	defer sr.Close()
	var chunks []*schema.Message
	for {
		c, err := sr.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		chunks = append(chunks, c)
	}
	return schema.ConcatMessages(chunks)
}

// 经过真正的模型客户端（eino-ext openai）：思考 + 正文总共比两个上限都长，但一直有输出，完整收到。
// 两段输出之间隔 50ms、上限 500ms，留 10 倍余量：CI 带 -race 跑、机器又忙的时候偶尔会卡顿一两百毫秒，
// 余量小了会误报“长时间没有输出”。总时长约 1 秒，仍然比两个上限都长。
func TestModelClientThinkingLongerThanLimits(t *testing.T) {
	srv := chunkServer(t, 12, 8, 50*time.Millisecond, 0) // 共约 1 秒
	msg, err := streamText(t, srv, 500*time.Millisecond, 500*time.Millisecond)
	if err != nil {
		t.Fatalf("一直有输出时不应该断：%v", err)
	}
	if msg.Content != strings.Repeat("答", 8) || msg.ReasoningContent != strings.Repeat("想", 12) {
		t.Fatalf("内容不对：%q / %q", msg.Content, msg.ReasoningContent)
	}
}

// 经过真正的模型客户端：输出到一半停住，Recv 报的错还能认出是空闲超时，并且可以接着问（agent.Resumable）。
func TestModelClientStallIsResumable(t *testing.T) {
	srv := chunkServer(t, 3, 6, 20*time.Millisecond, 5)
	_, err := streamText(t, srv, time.Second, 150*time.Millisecond)
	if !errors.Is(err, ErrModelIdle) {
		t.Fatalf("应该是空闲超时，实际 %v", err)
	}
	var r interface{ Resumable() bool }
	if !errors.As(err, &r) || !r.Resumable() {
		t.Fatalf("空闲超时应该能接着问：%v", err)
	}
	if !strings.Contains(err.Error(), "继续输出") {
		t.Fatalf("错误里应说明是继续输出时断的：%v", err)
	}
}
