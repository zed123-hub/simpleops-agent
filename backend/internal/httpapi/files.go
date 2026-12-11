package httpapi

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/docparse"
)

// 原件下载和预览共用的响应（知识库原件、聊天附件，见 docs/design/15）。
// 原件来自用户上传，不可信：
//   - 文字类（代码、Markdown、CSV……）一律按 text/plain 给出，上传的 .html、.svg 不会在本站当网页执行；
//   - nosniff 不让浏览器自己猜类型，CSP sandbox 即使被直接打开也没有脚本和同源权限；
//   - 内容按 sha256 寻址、不会变，用 ETag 让浏览器重复打开时不再下载（权限每次照样检查）。

// storedFile 是要发给浏览器的一个原件。
type storedFile struct {
	Name     string // 下载时的文件名
	SHA256   string
	Kind     string // docparse 的 Kind
	MIME     string
	Size     int64
	Download bool // true 时让浏览器保存成文件，否则在页面里显示
}

// serveStoredFile 写响应头，再用 write 把内容流式写出（不整个读进内存）。
func serveStoredFile(c *gin.Context, f storedFile, write func(w io.Writer) error) {
	etag := `"` + f.SHA256 + `"`
	c.Header("ETag", etag)
	c.Header("Cache-Control", "private, no-cache")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "sandbox; default-src 'none'")
	if match := c.GetHeader("If-None-Match"); match != "" && strings.Contains(match, etag) {
		c.Status(http.StatusNotModified)
		return
	}
	contentType := f.MIME
	switch {
	case f.Download:
		contentType = "application/octet-stream"
	case !docparse.IsBinaryKind(f.Kind) || contentType == "":
		contentType = "text/plain"
	}
	disposition := "inline"
	if f.Download {
		disposition = "attachment"
	}
	c.Header("Content-Type", contentType)
	c.Header("Content-Length", strconv.FormatInt(f.Size, 10))
	c.Header("Content-Disposition", contentDisposition(disposition, f.Name))
	c.Status(http.StatusOK)
	if c.Request.Method == http.MethodHead {
		return
	}
	if err := write(c.Writer); err != nil {
		// 响应头已经发出去了，只能中断连接，浏览器会提示下载失败。
		_ = c.Error(fmt.Errorf("发送原件失败：%w", err))
		c.Abort()
	}
}

// contentDisposition 生成带中文文件名的 Content-Disposition（RFC 6266：filename 给老浏览器的 ASCII 名，filename* 给 UTF-8 原名）。
func contentDisposition(kind, name string) string {
	name = path.Base(strings.ReplaceAll(name, `\`, "/"))
	if name == "." || name == "/" || name == "" {
		name = "file"
	}
	ascii := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	return fmt.Sprintf(`%s; filename="%s"; filename*=UTF-8''%s`, kind, ascii, url.PathEscape(name))
}

// sheetParams 读 Excel 预览的查询参数：sheet（工作表名，空表示第一个）、first（从第几行开始，默认 1）、limit（一屏几行，默认 200）。
func sheetParams(c *gin.Context) (sheet string, first, limit int) {
	first, _ = strconv.Atoi(c.Query("first"))
	limit, _ = strconv.Atoi(c.Query("limit"))
	if first < 1 {
		first = 1
	}
	if limit < 1 {
		limit = 200
	}
	return c.Query("sheet"), first, limit
}
