package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/knowledge"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// 来源预览经 Agent 转给知识库平台：
//   - 文档号、版本号不是数字的直接拒绝（拼不出 “..” 去碰平台别的接口）；
//   - 原件回答一定带 CSP 和 nosniff（平台没给时用兜底的 sandbox），SVG 之类不会在 Agent 的地址下执行；
//   - 平台不认 Agent 的令牌时转成 502，不让浏览器以为自己的登录过期。
func TestForwardKnowledge(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var gotPath, gotAuth string
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/api/v1/knowledge/documents/7/versions/2/file":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
		case "/api/v1/knowledge/documents/9":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"令牌已作废"}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Security-Policy", "default-src 'none'")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer platform.Close()

	sealer, err := secretbox.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := knowledge.NewPlatform(storagetest.Gorm(t), sealer,
		knowledge.Connection{URL: platform.URL, Token: "sok_test"}, "test", nil)
	h := &Handlers{Platform: p}
	r := gin.New()
	h.registerKnowledgeForward(r.Group("/api/v1"))

	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	w := get("/api/v1/knowledge/documents/7/versions/2/file")
	if w.Code != http.StatusOK || gotPath != "/api/v1/knowledge/documents/7/versions/2/file" || gotAuth != "Bearer sok_test" {
		t.Fatalf("原件没转对：%d %q %q", w.Code, gotPath, gotAuth)
	}
	if w.Header().Get("Content-Security-Policy") != forwardDefaultCSP || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("原件回答少了 CSP / nosniff：%v", w.Header())
	}

	if w = get("/api/v1/knowledge/documents"); w.Header().Get("Content-Security-Policy") != "default-src 'none'" {
		t.Fatalf("平台给的 CSP 应该原样转回：%v", w.Header())
	}

	gotPath = ""
	for _, bad := range []string{
		"/api/v1/knowledge/documents/../versions/../file",
		"/api/v1/knowledge/documents/1/versions/x",
		"/api/v1/knowledge/documents/-1",
	} {
		if w = get(bad); w.Code != http.StatusBadRequest {
			t.Errorf("%s 应该被拒绝，得到 %d", bad, w.Code)
		}
	}
	if gotPath != "" {
		t.Fatalf("不合法的路径不应该转到平台：%q", gotPath)
	}

	if w = get("/api/v1/knowledge/documents/9"); w.Code != http.StatusBadGateway {
		t.Fatalf("平台 401 应该转成 502，得到 %d", w.Code)
	}
}
