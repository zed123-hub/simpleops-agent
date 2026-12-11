package httpapi

import (
	"encoding/json"
	"fmt"
	"sync"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// sseWriter 把事件按 SSE 格式写给浏览器。
//
// SSE（Server-Sent Events）是一种简单的“服务器持续推送”格式，每条事件长这样：
//
//	event: tool_start
//	data: {"tool":"query_prometheus", ...}
//	（空行表示一条事件结束）
//
// 工具可能并发执行，事件会从多个 goroutine 同时到达，所以写入时加锁。
type sseWriter struct {
	mu sync.Mutex
	c  *gin.Context
}

// startSSE 设置 SSE 需要的响应头，返回写入器。
func startSSE(c *gin.Context) *sseWriter {
	header := c.Writer.Header()
	header.Set("Content-Type", "text/event-stream; charset=utf-8")
	header.Set("Cache-Control", "no-cache")
	header.Set("Connection", "keep-alive")
	header.Set("X-Accel-Buffering", "no") // 让 Nginx 等反向代理不要缓冲，事件才能实时到达
	c.Status(200)
	c.Writer.Flush()
	return &sseWriter{c: c}
}

// send 写入一条事件并立即发送。
func (w *sseWriter) send(e event.Event) {
	payload, err := json.Marshal(e.Data)
	if err != nil {
		payload = []byte(`{}`)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	fmt.Fprintf(w.c.Writer, "event: %s\ndata: %s\n\n", e.Type, payload)
	w.c.Writer.Flush()
}

// comment 写一行 SSE 注释（以冒号开头，浏览器会忽略），用来保持连接。
func (w *sseWriter) comment(text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	fmt.Fprintf(w.c.Writer, ": %s\n\n", text)
	w.c.Writer.Flush()
}
