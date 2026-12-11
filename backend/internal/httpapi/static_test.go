package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
