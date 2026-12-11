package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/productdocs"
)

// 官方文档接口：没启用时说明不可用；只能取目录里的页；返回来源说明和网上的链接。
func TestProductDocsEndpoints(t *testing.T) {
	get := func(router http.Handler, path string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return rec.Code, body
	}

	// 没启用：info 返回不可用，取页 404。
	off := NewRouter(&Handlers{})
	if code, body := get(off, "/api/v1/product-docs"); code != http.StatusOK || body["available"] != false {
		t.Fatalf("没启用时：%d %v", code, body)
	}
	if code, _ := get(off, "/api/v1/product-docs/pages/index"); code != http.StatusNotFound {
		t.Fatalf("没启用时取页应 404，实际 %d", code)
	}

	dir := t.TempDir()
	zh := filepath.Join(dir, "zh")
	if err := os.MkdirAll(zh, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"index.md":  "# 手册\n\n- [对话](chat.md)：提问\n",
		"chat.md":   "# 对话\n\n## 停止\n\n点停止。\n",
		"secret.md": "# 不在目录里\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(zh, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	docs, err := productdocs.New(productdocs.Config{
		LocalDir: dir, Offline: true, Version: "v0.8.2",
		BaseURL: "https://raw.githubusercontent.com/demo/simpleops",
	})
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(&Handlers{ProductDocs: docs})

	code, info := get(router, "/api/v1/product-docs")
	if code != http.StatusOK || info["available"] != true || info["version"] != "v0.8.2" ||
		info["web_url"] != "https://github.com/demo/simpleops/blob/v0.8.2/docs/manual/zh/index.md" {
		t.Fatalf("info：%d %v", code, info)
	}
	code, page := get(router, "/api/v1/product-docs/pages/chat")
	if code != http.StatusOK || page["title"] != "对话" || page["source_label"] != "安装包副本" ||
		page["url"] != "https://github.com/demo/simpleops/blob/v0.8.2/docs/manual/zh/chat.md" {
		t.Fatalf("取页：%d %v", code, page)
	}
	if hs, _ := page["headings"].([]any); len(hs) != 1 || hs[0] != "停止" {
		t.Fatalf("小节：%v", page["headings"])
	}
	for _, name := range []string{"secret", "..%2Fsecret", "chat%2F..%2Fsecret"} {
		if code, _ := get(router, "/api/v1/product-docs/pages/"+name); code != http.StatusNotFound {
			t.Errorf("%s 应 404，实际 %d", name, code)
		}
	}
}
