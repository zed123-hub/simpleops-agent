package httpapi

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// 请求体上限：普通接口 1MB，资源登记 2MB；超了回 413，不交给处理函数。
// 声明了长度的直接看长度；不声明长度（分块传）的读到超出为止。
func TestLimitBody(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(limitBody())
	var got int
	echo := func(c *gin.Context) {
		raw, err := io.ReadAll(c.Request.Body)
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		got = len(raw)
		c.Status(http.StatusOK)
	}
	router.POST("/api/v1/conversations", echo)
	router.PUT("/api/v1/inventory", echo)
	router.GET("/api/v1/me", echo)

	send := func(method, path string, size int, chunked bool) int {
		got = -1
		var body io.Reader = bytes.NewReader(bytes.Repeat([]byte("a"), size))
		if chunked {
			body = io.MultiReader(body) // 不是 *bytes.Reader，httptest 不会填 Content-Length
		}
		req := httptest.NewRequest(method, path, body)
		if chunked {
			req.ContentLength = -1
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code == http.StatusRequestEntityTooLarge && !strings.Contains(rec.Body.String(), "MB") {
			t.Fatalf("413 要说明上限是多少：%s", rec.Body.String())
		}
		return rec.Code
	}

	if code := send(http.MethodPost, "/api/v1/conversations", 1000, false); code != http.StatusOK || got != 1000 {
		t.Fatalf("小请求应照常处理，处理函数读到完整内容：%d，读到 %d", code, got)
	}
	if code := send(http.MethodPost, "/api/v1/conversations", 2<<20, false); code != http.StatusRequestEntityTooLarge || got != -1 {
		t.Fatalf("声明长度超过 1MB 应直接 413：%d", code)
	}
	if code := send(http.MethodPost, "/api/v1/conversations", 2<<20, true); code != http.StatusRequestEntityTooLarge || got != -1 {
		t.Fatalf("不声明长度、读到超过 1MB 也应 413：%d", code)
	}
	if code := send(http.MethodPut, "/api/v1/inventory", 3<<19, false); code != http.StatusOK || got != 3<<19 {
		t.Fatalf("资源登记放宽到 2MB，1.5MB 应能保存：%d", code)
	}
	if code := send(http.MethodPut, "/api/v1/inventory", 3<<20, false); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("资源登记超过 2MB 应 413：%d", code)
	}
	if code := send(http.MethodGet, "/api/v1/me", 0, false); code != http.StatusOK {
		t.Fatalf("没有请求体的请求直接放过：%d", code)
	}
}
