package productdocs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testIndex = `# SimpleOps 使用手册

- [快速上手](quickstart.md)：最低可用配置。
- [MCP 接入](./resources-mcp.md)：接 GitHub、GitLab。关键词：MCP
- [外部链接](https://example.com/x.md)
- [坏页名](../secret.md)
- [重复](quickstart.md)
`

const testMCPPage = "# MCP 接入\n\n概述。\n\n## 模板\n\n选模板。\n\n### GitHub\n\n只读地址。\n\n## 凭据\n\n```\n# 这不是标题\n```\n\n从下拉框选。\n"

// docsServer 是假的 GitHub raw 服务，记下每个路径被请求了几次。
type docsServer struct {
	*httptest.Server
	hits  map[string]*atomic.Int32
	pages map[string]string // 路径 → 内容
}

func newDocsServer(t *testing.T, pages map[string]string) *docsServer {
	t.Helper()
	s := &docsServer{hits: map[string]*atomic.Int32{}, pages: pages}
	for path := range pages {
		s.hits[path] = &atomic.Int32{}
	}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			http.Error(w, "只允许不带凭据的 GET", http.StatusBadRequest)
			return
		}
		body, ok := s.pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		s.hits[r.URL.Path].Add(1)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s
}

// writeLocal 在临时目录里放一份副本。
func writeLocal(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, "zh", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func mustNew(t *testing.T, cfg Config) *Docs {
	t.Helper()
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestFetchOnlineByVersionTagAndCache(t *testing.T) {
	srv := newDocsServer(t, map[string]string{
		"/v0.8.2/docs/manual/zh/index.md":         testIndex,
		"/v0.8.2/docs/manual/zh/resources-mcp.md": testMCPPage,
	})
	d := mustNew(t, Config{BaseURL: srv.URL + "/", Version: "v0.8.2", LocalDir: t.TempDir()})

	page, index, err := d.Page(context.Background(), "Resources-MCP.md")
	if err != nil {
		t.Fatal(err)
	}
	if page.Source != SourceOnline || page.Title != "MCP 接入" || page.Version != "v0.8.2" {
		t.Fatalf("应按 v0.8.2 的 tag 联网取到，得到 %+v", page)
	}
	if got := strings.Join(page.Headings, "|"); got != "模板|GitHub|凭据" {
		t.Fatalf("小节标题应跳过代码块里的 #，得到 %q", got)
	}
	if len(index.Entries) != 2 || index.Entries[0].Name != "quickstart" || index.Entries[1].Name != "resources-mcp" {
		t.Fatalf("目录只认同目录的合法页名、去重，得到 %+v", index.Entries)
	}
	if page.URL != srv.URL+"/v0.8.2/docs/manual/zh/resources-mcp.md" {
		t.Fatalf("推算不出网页地址时链接用取文档的地址，得到 %q", page.URL)
	}

	if _, _, err := d.Page(context.Background(), "resources-mcp"); err != nil {
		t.Fatal(err)
	}
	if n := srv.hits["/v0.8.2/docs/manual/zh/resources-mcp.md"].Load(); n != 1 {
		t.Fatalf("第二次应读缓存，实际联网 %d 次", n)
	}
}

func TestDevBuildReadsMainAndGitHubLinks(t *testing.T) {
	d := mustNew(t, Config{BaseURL: "https://raw.githubusercontent.com/owner/simpleops", Version: "dev"})
	if d.ref != "main" || d.VersionLabel() != "开发版" {
		t.Fatalf("开发版应取 main，得到 %s / %s", d.ref, d.VersionLabel())
	}
	if got := d.webURL("quickstart"); got != "https://github.com/owner/simpleops/blob/main/docs/manual/zh/quickstart.md" {
		t.Fatalf("raw.githubusercontent.com 应推算出 github.com 的链接，得到 %q", got)
	}
	if got := d.SourceLabel(&Page{Source: SourceOnline}); got != "GitHub" {
		t.Fatalf("来源应写 GitHub，得到 %q", got)
	}
	if refFor("v1.0.0-rc.1") != "v1.0.0-rc.1" || refFor("v0.8.2-3-gabc") != "v0.8.2-3-gabc" || refFor("0.8.2") != "main" {
		t.Fatal("只有 v 开头的版本号按 tag 取")
	}
}

func TestOnlineFailureFallsBackToLocalCopyAndWaits(t *testing.T) {
	srv := newDocsServer(t, map[string]string{}) // 什么都没有：全部 404
	local := writeLocal(t, map[string]string{"index.md": testIndex, "quickstart.md": "# 快速上手\n\n先配模型。\n"})
	now := time.Date(2026, 12, 9, 22, 0, 0, 0, time.UTC)
	d := mustNew(t, Config{BaseURL: srv.URL, Version: "v0.8.2", LocalDir: local, Now: func() time.Time { return now }})

	page, _, err := d.Page(context.Background(), "quickstart")
	if err != nil {
		t.Fatal(err)
	}
	if page.Source != SourceLocal || d.SourceLabel(page) != "安装包副本" || !strings.Contains(page.Content, "先配模型") {
		t.Fatalf("联网失败应读副本，得到 %+v", page)
	}
	if !d.cfg.Now().Before(d.onlineAfter) {
		t.Fatal("联网失败后应在一段时间内直接读副本")
	}

	// 等待期内不联网：把服务换成能返回内容的，也不会去取
	srv.pages["/v0.8.2/docs/manual/zh/index.md"] = testIndex
	srv.hits["/v0.8.2/docs/manual/zh/index.md"] = &atomic.Int32{}
	if _, err := d.Index(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := srv.hits["/v0.8.2/docs/manual/zh/index.md"].Load(); n != 0 {
		t.Fatalf("等待期内不应联网，实际 %d 次", n)
	}
	// 过了等待期重新联网
	now = now.Add(11 * time.Minute)
	ix, err := d.Index(context.Background())
	if err != nil || ix.Page.Source != SourceOnline {
		t.Fatalf("过了等待期应重新联网，得到 %+v %v", ix, err)
	}
}

func TestOfflineNeverTouchesNetwork(t *testing.T) {
	srv := newDocsServer(t, map[string]string{"/v0.8.2/docs/manual/zh/index.md": testIndex})
	local := writeLocal(t, map[string]string{"index.md": testIndex})
	d := mustNew(t, Config{BaseURL: srv.URL, Offline: true, Version: "v0.8.2", LocalDir: local})
	ix, err := d.Index(context.Background())
	if err != nil || ix.Page.Source != SourceLocal {
		t.Fatalf("offline 应只读副本，得到 %+v %v", ix, err)
	}
	if n := srv.hits["/v0.8.2/docs/manual/zh/index.md"].Load(); n != 0 {
		t.Fatalf("offline 不应联网，实际 %d 次", n)
	}
	if !d.Available() || d.Online() {
		t.Fatal("offline 且有副本：可用、不联网")
	}
	if mustNew(t, Config{LocalDir: t.TempDir()}).Available() {
		t.Fatal("没有地址也没有副本时不可用")
	}
}

func TestRejectsPagesNotInIndex(t *testing.T) {
	local := writeLocal(t, map[string]string{"index.md": testIndex, "quickstart.md": "# 快速上手\n", "hidden.md": "# 不在目录里\n"})
	d := mustNew(t, Config{LocalDir: local, Version: "v0.8.2"})
	for _, name := range []string{"hidden", "../secret", "zh/index", "https://evil.example.com/x", "", strings.Repeat("a", 65)} {
		if _, _, err := d.Page(context.Background(), name); !errors.Is(err, ErrUnknownPage) {
			t.Fatalf("%q 应被拒绝，得到 %v", name, err)
		}
	}
	page, _, err := d.Page(context.Background(), "index")
	if err != nil || page.Name != IndexPage {
		t.Fatalf("index 就是目录页，得到 %+v %v", page, err)
	}
}

func TestOnlineLimits(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(testIndex))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/index.md"):
			http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound) // 跳到别的主机
		case strings.HasSuffix(r.URL.Path, "/big.md"):
			_, _ = w.Write([]byte(strings.Repeat("a", maxPageBytes+1)))
		default:
			_, _ = w.Write([]byte{0xff, 0xfe, 0x00})
		}
	}))
	defer srv.Close()
	d := mustNew(t, Config{BaseURL: srv.URL, Version: "v0.8.2"})
	ctx := context.Background()
	if _, err := d.fetchOnline(ctx, "index"); err == nil || !strings.Contains(err.Error(), "不跟随") {
		t.Fatalf("不应跟随跳到别的主机，得到 %v", err)
	}
	if _, err := d.fetchOnline(ctx, "big"); err == nil || !strings.Contains(err.Error(), "超过") {
		t.Fatalf("超过大小上限应拒绝，得到 %v", err)
	}
	if _, err := d.fetchOnline(ctx, "binary"); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("不是文本应拒绝，得到 %v", err)
	}
	if _, err := d.Index(ctx); err == nil || !strings.Contains(err.Error(), "副本") {
		t.Fatalf("联网和副本都不行时说清楚两边的原因，得到 %v", err)
	}
}

func TestConfigValidation(t *testing.T) {
	for _, bad := range []string{"ftp://x", "raw.githubusercontent.com/a/b", "https://u:p@example.com", "https://example.com?x=1"} {
		if _, err := New(Config{BaseURL: bad}); err == nil {
			t.Fatalf("%q 应报错", bad)
		}
	}
	if _, err := New(Config{BaseURL: "https://gitee.com/raw/owner/simpleops", WebURL: "https://gitee.com/owner/simpleops"}); err != nil {
		t.Fatal(err)
	}
}

func TestSection(t *testing.T) {
	got, ok := Section(testMCPPage, "模板")
	if !ok || !strings.Contains(got, "### GitHub") || strings.Contains(got, "凭据") {
		t.Fatalf("应取到“模板”一节（含下级小节、不含下一节），得到 %q", got)
	}
	got, ok = Section(testMCPPage, "凭据")
	if !ok || !strings.Contains(got, "这不是标题") {
		t.Fatalf("最后一节取到结尾，代码块里的 # 不算标题，得到 %q", got)
	}
	if _, ok := Section(testMCPPage, "不存在"); ok {
		t.Fatal("找不到时返回 false")
	}
}

// 目录页的页标题和关键词（对话服务判断“是不是在问 SimpleOps 本身”用）。
func TestParseVocabulary(t *testing.T) {
	v := parseVocabulary("# 手册\n\n- [快速上手](quickstart.md)：最少要配什么。关键词：上手检查、最低可用配置\n" +
		"- [安全与数据去向](security.md)：两道防线。关键词：只读、白名单, CSP\n- [外部](https://example.com)\n" +
		"- [Quick start](quickstart.md): what to set up. Keywords: onboarding, demo model\n")
	if len(v.Titles) != 2 || v.Titles[0] != "快速上手" || v.Titles[1] != "安全与数据去向" {
		t.Fatalf("页标题：%v", v.Titles)
	}
	want := []string{"上手检查", "最低可用配置", "只读", "白名单", "CSP", "onboarding", "demo model"}
	if len(v.Keywords) != len(want) {
		t.Fatalf("关键词：%v", v.Keywords)
	}
	for i := range want {
		if v.Keywords[i] != want[i] {
			t.Fatalf("关键词：%v", v.Keywords)
		}
	}
}
