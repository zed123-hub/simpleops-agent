package httpapi

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/chat"
)

// 本文件是请求体的大小和读取时限（docs/design/04 “网页本身的防护”）。
//
//   - 大小：普通接口最多 1MB；上传附件 50MB、资源登记 2MB 单独放宽（bodyLimits）。超了直接回 413，不往下处理。
//   - 时限：普通接口的请求体要在 1 分钟内传完，上传附件 10 分钟。
//
// 为什么不用 http.Server.ReadTimeout：它对整个连接生效，请求体读完以后还在计时，到点会把请求的 context 取消，
// 问模型、测试 MCP 这类要等一两分钟才返回的接口会被误伤。所以这里只在“读请求体”这一段设时限：
// 普通接口在中间件里就把请求体整个读进内存（反正最多 1MB），读完马上清掉时限，再交给处理函数；
// 上传附件太大不读进内存，由处理函数解析完表单后清掉时限（clearReadDeadline）。

const (
	defaultBodyLimit  int64 = 1 << 20 // 普通接口的请求体上限
	bodyReadTimeout         = time.Minute
	uploadReadTimeout       = 10 * time.Minute
)

// bodyLimits 是请求体上限比默认大的接口（方法 + 路由 → 上限）。
var bodyLimits = map[string]int64{
	uploadRoute:                      chat.MaxAttachmentBytes + 1<<20, // 附件 50MB，再加上表单本身的开销
	"PUT /api/v1/inventory":          maxInventorySize,
	"POST /api/v1/inventory/changes": maxInventorySize,
	"POST /api/v1/inventory/move":    maxInventorySize,
}

// uploadRoute 是上传聊天附件的接口：请求体太大，不读进内存，时限也长一些。
const uploadRoute = "POST /api/v1/attachments"

// limitBody 限制请求体的大小和读取时限。没有请求体的请求（GET、看回答的 SSE）直接放过。
func limitBody() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Body == nil || c.Request.Body == http.NoBody || c.Request.ContentLength == 0 {
			c.Next()
			return
		}
		route := c.Request.Method + " " + c.FullPath()
		limit, ok := bodyLimits[route]
		if !ok {
			limit = defaultBodyLimit
		}
		if c.Request.ContentLength > limit {
			errorJSON(c, http.StatusRequestEntityTooLarge, tooLargeText(limit))
			return
		}
		rc := http.NewResponseController(c.Writer)
		if route == uploadRoute {
			_ = rc.SetReadDeadline(time.Now().Add(uploadReadTimeout))
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
			c.Next()
			return
		}
		_ = rc.SetReadDeadline(time.Now().Add(bodyReadTimeout))
		raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, limit))
		_ = rc.SetReadDeadline(time.Time{}) // 读完了：后面处理多久都不受影响
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge):
			errorJSON(c, http.StatusRequestEntityTooLarge, tooLargeText(limit))
			return
		case err != nil:
			errorJSON(c, http.StatusBadRequest, "读取请求内容失败（传得太慢或连接断开了）")
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(raw))
		c.Next()
	}
}

// clearReadDeadline 在上传接口解析完表单后调用：请求体已经读完，清掉读取时限，后面的处理不受影响。
func clearReadDeadline(c *gin.Context) {
	_ = http.NewResponseController(c.Writer).SetReadDeadline(time.Time{})
}

// tooLargeText 是请求体超过上限时的说明。
func tooLargeText(limit int64) string {
	if limit >= 1<<20 {
		return fmt.Sprintf("请求内容太大（这个接口最多 %d MB）", limit>>20)
	}
	return fmt.Sprintf("请求内容太大（这个接口最多 %d KB）", limit>>10)
}
