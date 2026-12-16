package kbmcp_test

// 这里测知识库平台对外的 MCP 接口（search + fetch），以及 Agent 那一侧（knowledge.Platform / Hub）经 MCP 用它的整条路：
// 知识库平台和 Agent 是两个程序，两边之间只有这一个约定，改坏了两边各自的测试都发现不了。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/kbmcp"
	"github.com/zed123-hub/simpleops-agent/internal/knowledge"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

const libraries = `{
  "version": 1,
  "projects": [{"id": "demo", "name": "演示项目", "environments": [
    {"id": "dev", "name": "开发环境", "timezone": "Asia/Tokyo"},
    {"id": "prod", "name": "生产环境", "timezone": "Asia/Tokyo"}
  ]}]}`

const token = "sok_test_token"

type platform struct {
	url  string
	docs map[string]uint // 标题 → 文档编号

	mu    sync.Mutex
	auths []string // 收到的 Authorization 头
}

// newPlatform 起一个只有 /mcp 的知识库平台：建好项目和几篇文档（含一篇草稿），检索索引也建好。
func newPlatform(t *testing.T) *platform {
	t.Helper()
	ctx := context.Background()
	db := storagetest.GormKnowledge(t)
	sealer, err := secretbox.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	queue := jobs.NewPGQueue(db)
	kb := rag.NewService(rag.Options{DB: db, Queue: queue, Sealer: sealer,
		Features: storage.Features{IterativeScan: false, AvoidParallelBuild: true}})
	inv, err := inventory.Parse([]byte(libraries))
	if err != nil {
		t.Fatal(err)
	}

	p := &platform{docs: map[string]uint{}}
	for _, d := range []rag.DocumentInput{
		{Environment: "", Title: "通用排查手册", Content: "# nginx\n\nnginx upstream timeout 时先看后端的连接数和慢请求。\n"},
		{Environment: "dev", Title: "开发环境说明", Content: "# nginx\n\n开发环境的 nginx upstream 指向 app-dev，timeout 设为 30 秒。\n"},
		{Environment: "prod", Title: "生产环境说明", Content: "# nginx\n\n生产环境的 nginx upstream timeout 是 60 秒。\n"},
		{Environment: "dev", Title: "未审核的复盘", Content: "# nginx\n\nnginx upstream timeout 复盘草稿。\n", Draft: true},
	} {
		d.ProjectID, d.By = "demo", "admin"
		res, err := kb.CreateDocument(ctx, d)
		if err != nil {
			t.Fatalf("建文档《%s》失败：%v", d.Title, err)
		}
		p.docs[d.Title] = res.Document.ID
	}
	handlers := kb.JobHandlers()
	for i := 0; ; i++ {
		job, err := queue.Claim(ctx, []string{rag.JobIndexDocument, rag.JobBuildGeneration, rag.JobMaintain}, "test")
		if err != nil {
			t.Fatal(err)
		}
		if job == nil {
			break
		}
		if err := handlers[job.Kind](ctx, job); err != nil {
			t.Fatalf("任务 %s 失败：%v", job.Kind, err)
		}
		queue.Complete(ctx, job.ID)
		if i > 100 {
			t.Fatal("建索引的任务一直执行不完")
		}
	}

	// 真的知识库平台在 /mcp 前面校验接口令牌（httpapi）；这里只记下请求头，看 Agent 有没有带上。
	inner := kbmcp.Handler(kbmcp.Deps{Knowledge: kb, Inventory: inv, PublicURL: "https://kb.example.com", Version: "test"})
	mux := http.NewServeMux()
	mux.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.auths = append(p.auths, r.Header.Get("Authorization"))
		p.mu.Unlock()
		switch r.Header.Get("Authorization") {
		case "Bearer " + token:
		case "Bearer " + otherProjectToken: // 只允许别的项目的令牌（httpapi 按令牌设置放进请求）
			r = r.WithContext(kbmcp.WithCaller(r.Context(), []string{"other"}))
		case "Bearer " + demoOnlyToken:
			r = r.WithContext(kbmcp.WithCaller(r.Context(), []string{"demo"}))
		default:
			http.Error(w, `{"error":"接口令牌不对"}`, http.StatusUnauthorized)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	// Agent 接上时读平台信息（令牌能看到的项目和环境库），这里写死一份和上面 libraries 一样的
	mux.HandleFunc("/api/v1/info", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, `{"error":"接口令牌不对"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"product":"simpleops-knowledge","version":"test","principal":{"name":"simpleops-agent","role":"operator"},
			"projects":[{"id":"demo","name":"演示","environments":[{"id":"dev","name":"开发"},{"id":"prod","name":"生产"}]}]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	p.url = srv.URL
	return p
}

// 限定了项目的令牌（测试里的假令牌）。
const (
	otherProjectToken = "sok_only-other-project"
	demoOnlyToken     = "sok_only-demo-project"
)

// session 用官方 MCP SDK 当“别的 Agent”连上去。
func (p *platform) session(t *testing.T) *mcp.ClientSession {
	return p.sessionWith(t, token)
}

func (p *platform) sessionWith(t *testing.T, tok string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "other-agent", Version: "v0"}, nil)
	httpClient := &http.Client{Transport: bearer{token: tok}}
	s, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: p.url + "/mcp", HTTPClient: httpClient}, nil)
	if err != nil {
		t.Fatalf("连不上 MCP：%v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func call[T any](t *testing.T, s *mcp.ClientSession, tool string, args map[string]any) (T, *mcp.CallToolResult) {
	t.Helper()
	var out T
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("调用 %s 出错：%v", tool, err)
	}
	if !res.IsError && res.StructuredContent != nil {
		raw, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s 的结果解析不了：%v", tool, err)
		}
	}
	return out, res
}

func titles(out kbmcp.SearchOutput) map[string]bool {
	m := map[string]bool{}
	for _, r := range out.Results {
		m[strings.TrimSuffix(r.Title, ".md")] = true // 页面上新建的文档显示名带 .md
	}
	return m
}

func TestOnlySearchAndFetchAndBothReadOnly(t *testing.T) {
	p := newPlatform(t)
	tools, err := p.session(t).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("工具 %s 没有标成只读", tool.Name)
		}
	}
	if strings.Join(names, ",") != "search,fetch" && strings.Join(names, ",") != "fetch,search" {
		t.Fatalf("对外只应有 search 和 fetch，实际 %v", names)
	}
}

func TestSearchScopesLibrariesAndHidesDrafts(t *testing.T) {
	p := newPlatform(t)
	s := p.session(t)

	out, res := call[kbmcp.SearchOutput](t, s, kbmcp.ToolSearch, map[string]any{"query": "nginx upstream timeout", "environment": "dev", "mode": "keyword"})
	if res.IsError {
		t.Fatalf("search 失败：%+v", res.Content)
	}
	got := titles(out)
	if !got["开发环境说明"] || !got["通用排查手册"] {
		t.Fatalf("dev 环境应查到本环境库和项目通用库，实际 %v", got)
	}
	if got["生产环境说明"] {
		t.Fatal("dev 环境查到了生产环境库的文档")
	}
	if got["未审核的复盘"] {
		t.Fatal("草稿不应被检索到")
	}
	for _, r := range out.Results {
		if r.ID != strconv.FormatUint(uint64(r.Metadata.DocumentID), 10) || r.Metadata.VersionNo != 1 || r.Metadata.Project != "demo" || r.Metadata.Library == "" {
			t.Errorf("结果的编号或扩展信息不对：%+v", r)
		}
		if !strings.HasPrefix(r.URL, "https://kb.example.com/#/knowledge/") || r.Text == "" {
			t.Errorf("结果缺原文地址或正文：%+v", r)
		}
		if r.Metadata.Content != "" {
			t.Error("正文只放在 text 里，metadata 不应重复一份")
		}
	}

	// 不填环境：只查项目通用库。
	out, _ = call[kbmcp.SearchOutput](t, s, kbmcp.ToolSearch, map[string]any{"query": "nginx upstream timeout", "mode": "keyword"})
	if got := titles(out); len(got) != 1 || !got["通用排查手册"] {
		t.Fatalf("不填环境时只应查通用库，实际 %v", got)
	}

	// 参数不对时是工具错误（IsError），不是协议错误。
	for _, args := range []map[string]any{
		{"query": "  "},
		{"query": "nginx", "project": "nope"},
		{"query": "nginx", "mode": "magic"},
	} {
		if _, res := call[kbmcp.SearchOutput](t, s, kbmcp.ToolSearch, args); !res.IsError {
			t.Errorf("参数 %v 应该报错", args)
		}
	}
}

func TestFetchReturnsPublishedDocumentOnly(t *testing.T) {
	p := newPlatform(t)
	s := p.session(t)

	id := strconv.FormatUint(uint64(p.docs["开发环境说明"]), 10)
	out, res := call[kbmcp.FetchOutput](t, s, kbmcp.ToolFetch, map[string]any{"id": id})
	if res.IsError {
		t.Fatalf("fetch 失败：%+v", res.Content)
	}
	if out.ID != id || out.Title == "" || !strings.Contains(out.Text, "timeout 设为 30 秒") {
		t.Fatalf("fetch 结果不对：%+v", out)
	}
	if out.Metadata.VersionNo != 1 || out.Metadata.Environment != "dev" || out.Metadata.Project != "demo" || out.Metadata.Library == "" {
		t.Fatalf("fetch 的扩展信息不对：%+v", out.Metadata)
	}

	draft := strconv.FormatUint(uint64(p.docs["未审核的复盘"]), 10)
	for _, bad := range []string{draft, "abc", "0", "999999"} {
		if _, res := call[kbmcp.FetchOutput](t, s, kbmcp.ToolFetch, map[string]any{"id": bad}); !res.IsError {
			t.Errorf("fetch %q 应该报错（草稿、不是数字、不存在都不给）", bad)
		}
	}
}

// Agent 一侧：用“设定 › 知识库”的地址和令牌经 MCP 查自家知识库，和别的 Agent 走同一条路。
func TestAgentPlatformUsesTheSameMCP(t *testing.T) {
	p := newPlatform(t)
	ctx := context.Background()
	agentDB := storagetest.Gorm(t) // Agent 自己的库：里面没有任何知识库的表
	sealer, err := secretbox.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	plat := knowledge.NewPlatform(agentDB, sealer, knowledge.Connection{URL: p.url, Token: token}, "test", nil)
	t.Cleanup(plat.Close)
	if !plat.Configured(ctx) {
		t.Fatal("写了地址和令牌应该算接上了")
	}

	hub := &knowledge.Hub{Platform: plat}
	res, err := hub.Search(ctx, knowledge.Query{ProjectID: "demo", Environment: "prod", Text: "nginx upstream timeout", Mode: knowledge.ModeKeyword})
	if err != nil {
		t.Fatalf("Agent 查自家知识库失败：%v", err)
	}
	seen := map[string]bool{}
	for _, h := range res.Hits {
		seen[strings.TrimSuffix(h.Title, ".md")] = true
		if h.SourceID != knowledge.OwnSourceID || h.Own == nil || h.Own.VersionNo != 1 || h.Content == "" {
			t.Errorf("自家知识库的命中应带扩展信息：%+v", h)
		}
	}
	if !seen["生产环境说明"] || !seen["通用排查手册"] || seen["开发环境说明"] {
		t.Fatalf("Agent 在 prod 环境应查到生产环境库和通用库，实际 %v", seen)
	}

	doc, err := plat.Fetch(ctx, strconv.FormatUint(uint64(p.docs["生产环境说明"]), 10))
	if err != nil || !strings.Contains(doc.Text, "60 秒") {
		t.Fatalf("Agent 取全文失败：%+v %v", doc, err)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.auths) == 0 {
		t.Fatal("知识库平台没收到请求")
	}
	for _, a := range p.auths {
		if a != "Bearer "+token {
			t.Fatalf("Agent 的请求没带接口令牌：%q", a)
		}
	}
}

// Agent 的项目、环境 ID 和知识库平台不一样时：在 Agent 里选了对应的项目和环境库，检索就查选的库。
func TestAgentMapsProjectAndLibrary(t *testing.T) {
	p := newPlatform(t)
	ctx := context.Background()
	sealer, err := secretbox.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	plat := knowledge.NewPlatform(storagetest.Gorm(t), sealer, knowledge.Connection{}, "test", nil)
	t.Cleanup(plat.Close)
	if _, err := plat.Save(ctx, knowledge.Input{URL: p.url, Token: token, Project: "nope"}, "admin"); err == nil {
		t.Fatal("选令牌看不到的项目应该保存不了")
	}
	if _, err := plat.Save(ctx, knowledge.Input{URL: p.url, Token: token, Project: "demo"}, "admin"); err != nil {
		t.Fatalf("保存设置失败：%v", err)
	}
	hub := &knowledge.Hub{Platform: plat}
	titles := func() map[string]bool {
		t.Helper()
		res, err := hub.Search(ctx, knowledge.Query{ProjectID: "shop", Environment: "production", Text: "nginx upstream timeout", Mode: knowledge.ModeKeyword})
		if err != nil {
			t.Fatalf("检索失败：%v", err)
		}
		seen := map[string]bool{}
		for _, h := range res.Hits {
			seen[strings.TrimSuffix(h.Title, ".md")] = true
		}
		return seen
	}

	// 没选环境库：平台上没有同 ID 的 production，只查通用库
	if seen := titles(); !seen["通用排查手册"] || seen["生产环境说明"] || seen["开发环境说明"] {
		t.Fatalf("没有对应的环境库时应只查通用库，实际 %v", seen)
	}
	b, err := plat.Binding(ctx, []inventory.ScopeSummary{{Scope: inventory.Scope{ProjectID: "shop", Environment: "production"}}})
	if err != nil || b.Project == nil || b.Project.ID != "demo" || b.Targets["production"].Library != "" {
		t.Fatalf("对应表不对：%+v %v", b, err)
	}

	// 选 prod：查生产环境库 + 通用库
	if err := plat.SetLibrary(ctx, "production", "prod", "admin"); err != nil {
		t.Fatal(err)
	}
	if seen := titles(); !seen["生产环境说明"] || !seen["通用排查手册"] || seen["开发环境说明"] {
		t.Fatalf("选了 prod 应查生产环境库和通用库，实际 %v", seen)
	}
	if err := plat.SetLibrary(ctx, "production", "staging", "admin"); err == nil {
		t.Fatal("选平台上没有的环境库应该报错")
	}

	// 改成只查通用库
	if err := plat.SetLibrary(ctx, "production", knowledge.NoLibrary, "admin"); err != nil {
		t.Fatal(err)
	}
	if seen := titles(); !seen["通用排查手册"] || seen["生产环境说明"] {
		t.Fatalf("选了只查通用库，实际 %v", seen)
	}

	// 换地址、换令牌不换项目时，选好的对应留着
	if err := plat.SetLibrary(ctx, "production", "prod", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := plat.Save(ctx, knowledge.Input{URL: p.url, Project: "demo"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if seen := titles(); !seen["生产环境说明"] {
		t.Fatalf("重新保存（项目没变）后对应应该还在，实际 %v", seen)
	}
}

// 令牌不对时，Agent 那边得到的是看得懂的错误，不是崩掉。
func TestAgentPlatformWrongTokenFails(t *testing.T) {
	p := newPlatform(t)
	ctx := context.Background()
	sealer, err := secretbox.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	plat := knowledge.NewPlatform(storagetest.Gorm(t), sealer, knowledge.Connection{URL: p.url, Token: "sok_wrong"}, "test", nil)
	t.Cleanup(plat.Close)
	res, err := (&knowledge.Hub{Platform: plat}).Search(ctx, knowledge.Query{ProjectID: "demo", Environment: "dev", Text: "nginx", Mode: knowledge.ModeKeyword})
	if err == nil && res != nil && len(res.Hits) > 0 {
		t.Fatal("令牌不对还查到了资料")
	}
	if err == nil && (res == nil || len(res.Notes) == 0) {
		t.Fatal("令牌不对时应该返回错误或在说明里写明查不了")
	}
}

// 令牌限定了项目：别的项目查不到也取不到全文；只允许一个项目时不填 project 就查它。
func TestTokenLimitedToProjects(t *testing.T) {
	p := newPlatform(t)
	other := p.sessionWith(t, otherProjectToken)
	if _, res := call[kbmcp.SearchOutput](t, other, kbmcp.ToolSearch, map[string]any{"query": "nginx timeout", "project": "demo"}); !res.IsError {
		t.Fatal("只允许别的项目的令牌不应该能查 demo")
	}
	if _, res := call[kbmcp.SearchOutput](t, other, kbmcp.ToolSearch, map[string]any{"query": "nginx timeout"}); !res.IsError {
		t.Fatal("令牌能看到的项目一个都没有时应该报错")
	}
	id := strconv.FormatUint(uint64(p.docs["开发环境说明"]), 10)
	if _, res := call[kbmcp.FetchOutput](t, other, kbmcp.ToolFetch, map[string]any{"id": id}); !res.IsError {
		t.Fatal("只允许别的项目的令牌不应该能取 demo 的文档")
	}

	demo := p.sessionWith(t, demoOnlyToken)
	out, res := call[kbmcp.SearchOutput](t, demo, kbmcp.ToolSearch, map[string]any{"query": "nginx upstream timeout", "environment": "dev"})
	if res.IsError || !titles(out)["开发环境说明"] {
		t.Fatalf("只允许 demo 的令牌不填项目也该查 demo：%+v %+v", res.Content, titles(out))
	}
	if _, res := call[kbmcp.FetchOutput](t, demo, kbmcp.ToolFetch, map[string]any{"id": id}); res.IsError {
		t.Fatalf("只允许 demo 的令牌应该能取 demo 的文档：%+v", res.Content)
	}
}
