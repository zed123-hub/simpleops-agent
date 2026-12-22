package httpapi

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// 主页面（包括单页应用的各个地址）带主页面的 CSP，预览页带自己更严的 CSP，静态资源不带页面 CSP。
func TestWebPagesCarryCSP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	for name, body := range map[string]string{"index.html": "<html>main</html>", "viewer.html": "<html>viewer</html>", "assets/main.js": "console.log(1)"} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	router := gin.New()
	serveWeb(router, os.DirFS(dir))

	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	for _, path := range []string{"/", "/knowledge/3"} {
		rec := get(path)
		if rec.Header().Get("Content-Security-Policy") != mainCSP || !strings.Contains(rec.Body.String(), "main") {
			t.Errorf("%s 应返回主页面并带主页面 CSP，得到 %q", path, rec.Header().Get("Content-Security-Policy"))
		}
	}
	if got := get("/index.html").Header().Get("Content-Security-Policy"); got != mainCSP {
		t.Errorf("/index.html 应带主页面 CSP，得到 %q", got)
	}
	if !strings.Contains(mainCSP, "img-src 'self' blob: data:") || !strings.Contains(mainCSP, "script-src 'self';") {
		t.Error("主页面不能加载外站图片和脚本")
	}
	if got := get("/viewer.html").Header().Get("Content-Security-Policy"); got != viewerCSP {
		t.Errorf("预览页应带自己的 CSP，得到 %q", got)
	}
	asset := get("/assets/main.js")
	if got := asset.Header().Get("Content-Security-Policy"); got != "" {
		t.Errorf("静态资源不带页面 CSP，得到 %q", got)
	}
	if asset.Header().Get("Access-Control-Allow-Origin") != "*" || !strings.Contains(asset.Body.String(), "console.log") {
		t.Errorf("静态资源应允许隔离的预览页读取，得到 %v %q", asset.Header(), asset.Body.String())
	}
	// 想用 ../ 读网页目录以外的文件：读不到，按单页应用的地址处理，返回主页面。
	if rec := get("/assets/../../etc/passwd"); !strings.Contains(rec.Body.String(), "main") {
		t.Errorf("网页目录以外的路径应返回主页面，得到 %d %q", rec.Code, rec.Body.String())
	}
	// 接口地址写错时返回 JSON 的“不存在”，不返回网页。
	if rec := get("/api/v1/nothing"); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "main") {
		t.Errorf("不存在的接口应返回 404，得到 %d %q", rec.Code, rec.Body.String())
	}
}

// 没有网页文件（前端没打包、也没配目录）时不注册网页，访问 / 是 404。
func TestNoWebFiles(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	serveWeb(router, nil)
	serveWeb(router, os.DirFS(t.TempDir())) // 目录里没有 index.html 也一样
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("没有网页文件时应是 404，得到 %d", rec.Code)
	}
}

// 网页的文字类文件（脚本、样式、页面）压缩后再传，首次打开快得多；内容和头不能因此变样。
func TestWebFilesAreCompressed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script := strings.Repeat("console.log('你好');\n", 500)
	write("index.html", "<html>main"+strings.Repeat(" ", 2000)+"</html>")
	write("assets/index-DfGh12_a.js", script)
	write("assets/pdfjs/cmaps/Adobe-GB1-UCS2.bcmap", strings.Repeat("x", 5000))
	write("assets/tiny-AbCdEf12.css", "a{}")
	router := gin.New()
	serveWeb(router, os.DirFS(dir))

	get := func(path string, header map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		for k, v := range header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	unzip := func(rec *httptest.ResponseRecorder) string {
		t.Helper()
		r, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
		if err != nil {
			t.Fatalf("不是 gzip 内容：%v", err)
		}
		raw, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	gz := map[string]string{"Accept-Encoding": "gzip, deflate, br"}

	// 脚本：压缩后内容一样，类型、跨来源头照旧；文件名带内容哈希，可以一直缓存。
	rec := get("/assets/index-DfGh12_a.js", gz)
	if rec.Header().Get("Content-Encoding") != "gzip" || unzip(rec) != script || rec.Body.Len() > len(script)/5 {
		t.Fatalf("脚本应压缩后传，得到 %v，%d 字节", rec.Header(), rec.Body.Len())
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "javascript") || rec.Header().Get("Access-Control-Allow-Origin") != "*" ||
		!strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("压缩后的头不对：%v", rec.Header())
	}
	// 主页面：压缩、CSP 都在；每次都要问一下有没有新版本，不然升级后还会打开旧页面。
	rec = get("/", gz)
	if rec.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(unzip(rec), "main") ||
		rec.Header().Get("Content-Security-Policy") != mainCSP || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("主页面应压缩、带 CSP、每次核对新版本：%v", rec.Header())
	}
	// 没变过的文件回 304，不重新传。
	since := map[string]string{"Accept-Encoding": "gzip", "If-Modified-Since": rec.Header().Get("Last-Modified")}
	if rec := get("/", since); rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Errorf("没变过应回 304：%d，%d 字节", rec.Code, rec.Body.Len())
	}

	// 浏览器不认 gzip、只要一段、二进制文件、很小的文件：照原样传。
	for name, tc := range map[string]struct {
		path, want string
		header     map[string]string
	}{
		"不认 gzip":  {"/assets/index-DfGh12_a.js", script, nil},
		"明确不要":     {"/assets/index-DfGh12_a.js", script, map[string]string{"Accept-Encoding": "br, gzip;q=0"}},
		"只要一段":     {"/assets/index-DfGh12_a.js", script[:10], map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=0-9"}},
		"二进制":      {"/assets/pdfjs/cmaps/Adobe-GB1-UCS2.bcmap", strings.Repeat("x", 5000), gz},
		"很小，压了也不省": {"/assets/tiny-AbCdEf12.css", "a{}", gz},
	} {
		rec := get(tc.path, tc.header)
		if rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != tc.want {
			t.Errorf("%s：应照原样传，得到 %v，%d 字节", name, rec.Header(), rec.Body.Len())
		}
	}
	// 文件名里没有内容哈希的（pdf.js 的字体表）不能一直缓存：升级后内容可能变。
	if cc := get("/assets/pdfjs/cmaps/Adobe-GB1-UCS2.bcmap", gz).Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("没有哈希的文件每次都要核对，得到 %q", cc)
	}

	// 升级后旧页面来要已经没有的脚本：回 404。以前回主页面，浏览器把网页当脚本执行，报错看不出原因。
	if rec := get("/assets/old-12345678.js", gz); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "main") {
		t.Errorf("不存在的脚本应回 404：%d %q", rec.Code, rec.Body.String())
	}

	// 开发时读目录：文件改了要传新的，不能还给压缩过的旧内容。
	write("index.html", "<html>second"+strings.Repeat(" ", 2000)+"</html>")
	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(filepath.Join(dir, "index.html"), later, later); err != nil {
		t.Fatal(err)
	}
	if body := unzip(get("/", gz)); !strings.Contains(body, "second") {
		t.Errorf("文件改过后应传新内容，得到 %.40q", body)
	}
}
