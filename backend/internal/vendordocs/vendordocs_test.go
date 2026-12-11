package vendordocs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// fakeOfficial 是模拟的官方站点：GitHub Releases 接口、OSV.dev、变更记录文件、发布说明页都在同一个 https 服务上。
type fakeOfficial struct {
	srv      *httptest.Server
	hits     atomic.Int64
	osvBody  atomic.Value // 最近一次 OSV 请求体
	evilHost string       // /redirect 跳去的主机（不在白名单上）
}

func newFake(t *testing.T) *fakeOfficial {
	f := &fakeOfficial{}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/web/releases", func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		if r.URL.Query().Get("page") != "1" {
			_, _ = w.Write([]byte("[]"))
			return
		}
		list := []map[string]any{
			{"tag_name": "web-2.0.0-rc.1", "name": "2.0.0 RC1", "body": "试用版", "html_url": "https://example.com/r/2.0.0-rc.1", "published_at": "2026-11-01T00:00:00Z", "prerelease": true},
			{"tag_name": "web-1.10.0", "name": "1.10.0", "body": "## 变更\n- 默认关闭 TLS 1.0\n- 修复 worker 泄漏", "html_url": "https://example.com/r/1.10.0", "published_at": "2026-10-01T00:00:00Z"},
			{"tag_name": "web-1.9.2", "name": "1.9.2", "body": "- 修复 upstream 超时\n- 文档更新", "html_url": "https://example.com/r/1.9.2", "published_at": "2026-09-01T00:00:00Z"},
			{"tag_name": "web-1.9.1", "name": "1.9.1", "body": "- 修复 TLS 握手崩溃", "html_url": "https://example.com/r/1.9.1", "published_at": "2026-08-01T00:00:00Z"},
			{"tag_name": "web-1.9.0", "name": "1.9.0", "body": "- 新功能", "html_url": "https://example.com/r/1.9.0", "published_at": "2026-07-01T00:00:00Z"},
			{"tag_name": "nightly", "name": "nightly", "body": "x", "html_url": "https://example.com/r/n"},
			{"tag_name": "web-1.8.0", "draft": true},
		}
		_ = json.NewEncoder(w).Encode(list)
	})
	mux.HandleFunc("/CHANGES", func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		fmt.Fprint(w, "\nChanges with web 1.10.0    01 Oct 2026\n\n    *) Change: TLS 1.0 off.\n\n"+
			"Changes with web 1.9.2    01 Sep 2026\n\n    *) Bugfix: upstream timeout.\n\n"+
			"Changes with web 1.9.1    01 Aug 2026\n\n    *) Bugfix: crash.\n")
	})
	mux.HandleFunc("/changelog/CHANGELOG-1.4.md", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "# v1.4.2\n\n- 修 4.2\n\n# v1.4.1\n\n- 修 4.1\n")
	})
	mux.HandleFunc("/changelog/CHANGELOG-1.5.md", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "# v1.5.0\n\n- 新 5.0\n")
	})
	mux.HandleFunc("/release/16.4/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<html><head><script>x()</script></head><body><nav>菜单</nav><main><h1>Release 16.4</h1>`+
			`<p>修复了 <b>VACUUM</b> 的问题。</p><ul><li>复制槽泄漏</li><li>其他</li></ul></main><footer>版权</footer></body></html>`)
	})
	mux.HandleFunc("/v1/query", func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		f.osvBody.Store(string(body))
		if r.Method != http.MethodPost {
			http.Error(w, "post only", http.StatusMethodNotAllowed)
			return
		}
		fmt.Fprint(w, `{"vulns":[
		  {"id":"GHSA-aaaa","summary":"请求走私","aliases":["CVE-2026-0001"],"published":"2026-09-10T00:00:00Z",
		   "database_specific":{"severity":"HIGH"},
		   "affected":[{"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"1.9.2"}]},{"type":"GIT","events":[{"fixed":"0123456789abcdef0123"}]}]}]},
		  {"id":"CVE-2026-0001","summary":"同一条（别名）","published":"2026-09-10T00:00:00Z"},
		  {"id":"OSV-2026-7","details":"内存越界读取。\n\n更多细节","published":"2026-10-01T00:00:00Z","severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N"}]}
		]}`)
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://"+f.evilHost+"/x", http.StatusFound)
	})
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	f.evilHost = "evil.example.invalid"
	return f
}

// newTestService 建一个服务：内置目录换成指向模拟站点的几个来源，并打开总开关。
func newTestService(t *testing.T, f *fakeOfficial) *Service {
	t.Helper()
	base := f.srv.URL
	builtins := []Source{
		{ID: "web", Name: "Web Server", Aliases: []string{"webd"}, GitHub: "acme/web", TagFormat: "web-{version}",
			OSV: []OSVPackage{{Ecosystem: "GIT", Name: "https://github.com/acme/web", Version: "web-{version}"}}, SecurityPage: "https://example.com/security"},
		{ID: "webchanges", Name: "Web (CHANGES)", Changelog: base + "/CHANGES", Heading: `^Changes with web (?P<v>\S+)`},
		{ID: "kube", Name: "Kube", Changelog: base + "/changelog/CHANGELOG-{major}.{minor}.md", Heading: `^# v(?P<v>\d+\.\d+\.\d+\S*)`},
		{ID: "pg", Name: "PG", NotesPage: base + "/release/{version}/"},
		{ID: "bounce", Name: "Bounce", NotesPage: base + "/redirect?v={version}"},
	}
	svc, err := New(context.Background(), storagetest.Gorm(t), Config{GitHubAPI: base, OSVAPI: base, HTTPClient: f.srv.Client(), Builtins: builtins})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Save(context.Background(), Settings{Enabled: true}, "admin"); err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestVersions(t *testing.T) {
	for _, bad := range []string{"10.0.0.1", "nginx 1.2", "../etc", "1.2/3", "abc", "1.2.3?x=1", strings.Repeat("1", 41)} {
		if _, err := CleanVersion(bad); !errors.Is(err, ErrBadVersion) {
			t.Errorf("%q 应该被拒绝", bad)
		}
	}
	for in, want := range map[string]string{"v1.24.0": "1.24.0", " 7.2.4 ": "7.2.4", "1.29.2+k3s1": "1.29.2+k3s1", "": ""} {
		if got, err := CleanVersion(in); err != nil || got != want {
			t.Errorf("CleanVersion(%q) = %q, %v", in, got, err)
		}
	}
	order := []string{"1.9", "1.9.1", "1.10.0-rc.2", "1.10.0-rc.10", "1.10.0", "1.10.0+k3s1", "2.0"}
	for i := 1; i < len(order); i++ {
		a, _ := parseVersion(order[i-1])
		b, _ := parseVersion(order[i])
		if compare(a, b) >= 0 {
			t.Errorf("%s 应该小于 %s", order[i-1], order[i])
		}
	}
	if got := expand("https://x/{major}.{minor}/news-{major}-{minor}-{patch}.html", "8.0.36"); got != "https://x/8.0/news-8-0-36.html" {
		t.Errorf("expand: %s", got)
	}
	// 中途改过标签格式的项目（Moby 29 起 docker-v29.x.y，之前 v28.x.y）
	moby := Source{ID: "docker", Name: "Docker", GitHub: "moby/moby", TagFormat: "docker-v{version}|v{version}"}
	for tag, want := range map[string]string{"docker-v29.9.3": "29.9.3", "v28.5.1": "28.5.1", "docker-v29.10.0-rc.2": "29.10.0-rc.2"} {
		if got, ok := moby.versionFromTag(tag); !ok || got != want {
			t.Errorf("versionFromTag(%q) = %q, %v", tag, got, ok)
		}
	}
	if _, ok := moby.versionFromTag("api/v1.52"); ok {
		t.Error("api/v1.52 这种模块标签不算版本")
	}
	if err := moby.Validate(); err != nil {
		t.Errorf("几种标签格式用 | 隔开应该合法：%v", err)
	}
	moby.TagFormat = "docker-v|v{version}"
	if err := moby.Validate(); err == nil {
		t.Error("每种标签格式都要有 {version}")
	}
}

func TestBuiltinCatalogValid(t *testing.T) {
	ids := map[string]bool{}
	for _, s := range builtinSources {
		s := s
		if err := s.Validate(); err != nil {
			t.Errorf("内置来源 %s 不合法：%v", s.ID, err)
		}
		if ids[s.ID] {
			t.Errorf("内置来源编号重复：%s", s.ID)
		}
		ids[s.ID] = true
	}
	bad := Source{ID: "x", Name: "X", NotesPage: "http://example.com/{version}"}
	if err := bad.Validate(); err == nil {
		t.Error("http 地址应该被拒绝")
	}
	bad = Source{ID: "x", Name: "X", NotesPage: "https://example.com/{host}"}
	if err := bad.Validate(); err == nil {
		t.Error("模板里只允许版本号占位")
	}
}

func TestGitHubReleasesRange(t *testing.T) {
	f := newFake(t)
	svc := newTestService(t, f)
	ctx := context.Background()

	res, err := svc.Lookup(ctx, Request{Product: "webd", Kind: KindReleases, FromVersion: "1.9.0"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Product != "web" || res.Latest != "1.10.0" || res.To != "1.10.0" || res.SourceType != "GitHub Releases" {
		t.Fatalf("结果不对：%+v", res)
	}
	var got []string
	for _, r := range res.Releases {
		got = append(got, r.Version)
	}
	if strings.Join(got, ",") != "1.9.1,1.9.2,1.10.0" {
		t.Errorf("范围应为 1.9.1,1.9.2,1.10.0（不含预发布、草稿、nightly），实际 %v", got)
	}
	if len(res.Fetched) != 1 || res.Fetched[0].Cached {
		t.Errorf("第一次应该出站一次：%+v", res.Fetched)
	}

	// 关键字只在本地筛选
	res, err = svc.Lookup(ctx, Request{Product: "web", FromVersion: "1.9.0", ToVersion: "1.10.0", Keyword: "tls"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Releases) != 2 || res.Omitted != 1 || !strings.Contains(res.Releases[1].Notes, "TLS 1.0") || strings.Contains(res.Releases[1].Notes, "worker") || !strings.Contains(res.Releases[1].Notes, "## 变更") {
		t.Errorf("关键字筛选不对：%+v", res.Releases)
	}
	if !res.Fetched[0].Cached {
		t.Error("第二次应该用缓存")
	}
	if f.hits.Load() != 1 {
		t.Errorf("GitHub 接口应只被请求 1 次，实际 %d", f.hits.Load())
	}

	// 只给目标版本：只取那一个
	res, _ = svc.Lookup(ctx, Request{Product: "web", ToVersion: "1.9.2"})
	if len(res.Releases) != 1 || res.Releases[0].Version != "1.9.2" {
		t.Errorf("只给目标版本时应只取那一个：%+v", res.Releases)
	}
	// 不存在的目标版本
	res, _ = svc.Lookup(ctx, Request{Product: "web", FromVersion: "1.9.0", ToVersion: "1.9.9"})
	if len(res.Notes) == 0 || !strings.Contains(res.Notes[0], "没有找到版本 1.9.9") {
		t.Errorf("应提示找不到版本：%v", res.Notes)
	}
	// 版本列表
	res, err = svc.Lookup(ctx, Request{Product: "web", Kind: KindVersions})
	if err != nil || len(res.Releases) != 4 || res.Releases[0].Version != "1.10.0" || res.Releases[0].Notes != "" {
		t.Errorf("版本列表不对：%+v %v", res, err)
	}
}

func TestChangelogAndNotesPage(t *testing.T) {
	f := newFake(t)
	svc := newTestService(t, f)
	ctx := context.Background()

	res, err := svc.Lookup(ctx, Request{Product: "webchanges", FromVersion: "1.9.1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.SourceType != "变更记录文件" || len(res.Releases) != 2 || res.Releases[0].Version != "1.9.2" ||
		!strings.Contains(res.Releases[0].Notes, "upstream timeout") || !strings.HasPrefix(res.Releases[0].Title, "Changes with web 1.9.2") {
		t.Errorf("CHANGES 切分不对：%+v", res.Releases)
	}

	// 一个小版本一个文件：1.4.1 → 1.5.0 要读 1.4 和 1.5 两个文件
	res, err = svc.Lookup(ctx, Request{Product: "kube", FromVersion: "1.4.1", ToVersion: "1.5.0"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range res.Releases {
		got = append(got, r.Version)
	}
	if strings.Join(got, ",") != "1.4.2,1.5.0" || len(res.Fetched) != 2 {
		t.Errorf("按小版本分文件不对：%v（读了 %d 个文件）", got, len(res.Fetched))
	}
	if _, err := svc.Lookup(ctx, Request{Product: "kube", FromVersion: "1.4.1"}); err == nil {
		t.Error("分文件又没有 GitHub 时应要求给出目标版本")
	}

	// 一个版本一页：HTML 转文字，去掉脚本、导航、页脚
	res, err = svc.Lookup(ctx, Request{Product: "pg", FromVersion: "16.2", ToVersion: "16.4"})
	if err != nil {
		t.Fatal(err)
	}
	notes := res.Releases[0].Notes
	if !strings.Contains(notes, "# Release 16.4") || !strings.Contains(notes, "- 复制槽泄漏") || strings.Contains(notes, "菜单") || strings.Contains(notes, "x()") {
		t.Errorf("发布说明页转文字不对：%q", notes)
	}
	if len(res.Notes) == 0 || !strings.Contains(res.Notes[0], "分别查") {
		t.Errorf("应说明只取了目标版本：%v", res.Notes)
	}
	if _, err := svc.Lookup(ctx, Request{Product: "pg", ToVersion: "16.99"}); err == nil || !strings.Contains(err.Error(), "没有版本 16.99") {
		t.Errorf("不存在的版本页应报错：%v", err)
	}
}

func TestSecurityOSV(t *testing.T) {
	f := newFake(t)
	svc := newTestService(t, f)
	res, err := svc.Lookup(context.Background(), Request{Product: "web", Kind: KindSecurity, FromVersion: "1.9.1"})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := f.osvBody.Load().(string)
	var q map[string]any
	_ = json.Unmarshal([]byte(body), &q)
	if q["version"] != "web-1.9.1" || len(q) != 2 {
		t.Errorf("OSV 请求体应只有包名和版本号：%s", body)
	}
	if len(res.Vulns) != 2 {
		t.Fatalf("别名相同的应合并成一条，实际 %d 条：%+v", len(res.Vulns), res.Vulns)
	}
	if res.Vulns[0].ID != "OSV-2026-7" || res.Vulns[0].Summary != "内存越界读取。" || res.Vulns[0].Severity != "CVSS_V3" {
		t.Errorf("排序或摘要不对：%+v", res.Vulns[0])
	}
	v := res.Vulns[1]
	if v.Severity != "HIGH" || strings.Join(v.Fixed, ",") != "1.9.2" || strings.Join(v.Aliases, ",") != "CVE-2026-0001" {
		t.Errorf("漏洞字段不对：%+v", v)
	}
	if len(res.Notes) == 0 || !strings.Contains(res.Notes[len(res.Notes)-1], "不代表没有漏洞") {
		t.Errorf("应说明漏洞库不全：%v", res.Notes)
	}
	// 没配漏洞库的来源：只给安全公告页
	res, err = svc.Lookup(context.Background(), Request{Product: "pg", Kind: KindSecurity, FromVersion: "16.2"})
	if err != nil || len(res.Vulns) != 0 || len(res.Notes) == 0 {
		t.Errorf("没配漏洞库时应只给说明：%+v %v", res, err)
	}
}

func TestAllowlistAndSettings(t *testing.T) {
	f := newFake(t)
	svc := newTestService(t, f)
	ctx := context.Background()

	// 跳转到白名单外的主机：拒绝
	if _, err := svc.Lookup(ctx, Request{Product: "bounce", ToVersion: "1.0"}); err == nil || !strings.Contains(err.Error(), "白名单") {
		t.Errorf("跳到白名单外应被拒绝：%v", err)
	}
	// 停用的来源查不到，也不在白名单上
	view, err := svc.Save(ctx, Settings{Enabled: true, Disabled: []string{"pg", "nope"}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(view.Disabled, ",") != "pg" {
		t.Errorf("不认识的编号应被去掉：%v", view.Disabled)
	}
	if _, err := svc.Lookup(ctx, Request{Product: "pg", ToVersion: "16.4"}); !errors.Is(err, ErrUnknownProduct) {
		t.Errorf("停用的来源应查不到：%v", err)
	}
	// 管理员加的来源：校验、去重
	if _, err := svc.Save(ctx, Settings{Custom: []Source{{ID: "my", Name: "Mine", NotesPage: "http://x/{version}"}}}, "admin"); !errors.Is(err, ErrInvalid) {
		t.Errorf("http 地址应被拒绝：%v", err)
	}
	if _, err := svc.Save(ctx, Settings{Custom: []Source{{ID: "my", Name: "A", GitHub: "a/b"}, {ID: "my", Name: "B", GitHub: "c/d"}}}, "admin"); !errors.Is(err, ErrInvalid) {
		t.Errorf("重复编号应被拒绝：%v", err)
	}
	if _, err := svc.Save(ctx, Settings{ProxyURL: "http://u:p@proxy:3128"}, "admin"); !errors.Is(err, ErrInvalid) {
		t.Errorf("带账号的代理应被拒绝：%v", err)
	}
	view, err = svc.Save(ctx, Settings{Enabled: true, Custom: []Source{{ID: "my", Name: "Mine", GitHub: "acme/web", TagFormat: "web-{version}"}}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	var mine *SourceView
	for i := range view.Sources {
		if view.Sources[i].ID == "my" {
			mine = &view.Sources[i]
		}
	}
	if mine == nil || !mine.Custom || !mine.Enabled {
		t.Fatalf("自己加的来源应列出来：%+v", view.Sources)
	}
	// 开关：总开关关着不可用；无人值守要单独开
	if !svc.Available(false) || svc.Available(true) {
		t.Error("总开关开、无人值守没开时：有人看着可用，无人值守不可用")
	}
	_, _ = svc.Save(ctx, Settings{Enabled: false, Unattended: true}, "admin")
	if svc.Available(false) || svc.Available(true) {
		t.Error("总开关关着时都不可用")
	}
	// 重新读一遍：设置存进了数据库
	again, err := New(ctx, svc.db, svc.cfg)
	if err != nil || again.Current().Enabled || !again.Current().Unattended {
		t.Errorf("设置没存住：%+v %v", again.Current(), err)
	}
}

// 版本列表也按 prefer_changelog 定先后，一个来源取不到时用另一个（nginx 先读 nginx.org 的 CHANGES，不占 GitHub 次数）。
func TestVersionsSourceOrderAndFallback(t *testing.T) {
	f := newFake(t)
	base := f.srv.URL
	builtins := []Source{
		{ID: "pref", Name: "Pref", GitHub: "acme/web", TagFormat: "web-{version}", Changelog: base + "/CHANGES", Heading: `^Changes with web (?P<v>\S+)`, PreferChangelog: true},
		{ID: "fallback", Name: "Fallback", GitHub: "acme/missing", Changelog: base + "/CHANGES", Heading: `^Changes with web (?P<v>\S+)`},
		{ID: "pagesonly", Name: "PagesOnly", NotesPage: base + "/release/{version}/"},
	}
	svc, err := New(context.Background(), storagetest.Gorm(t), Config{GitHubAPI: base, OSVAPI: base, HTTPClient: f.srv.Client(), Builtins: builtins})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Save(context.Background(), Settings{Enabled: true}, "admin"); err != nil {
		t.Fatal(err)
	}
	before := f.hits.Load()
	res, err := svc.Lookup(context.Background(), Request{Product: "pref", Kind: KindVersions})
	if err != nil || res.SourceType != "变更记录文件" || res.Latest != "1.10.0" || f.hits.Load()-before != 1 {
		t.Fatalf("优先变更记录时只读 CHANGES：%+v %v（请求 %d 次）", res, err, f.hits.Load()-before)
	}
	res, err = svc.Lookup(context.Background(), Request{Product: "fallback", Kind: KindVersions})
	if err != nil || res.SourceType != "变更记录文件" || len(res.Releases) != 3 {
		t.Fatalf("GitHub 取不到时用变更记录：%+v %v", res, err)
	}
	if _, err := svc.Lookup(context.Background(), Request{Product: "pagesonly", Kind: KindVersions}); err == nil || !strings.Contains(err.Error(), "没有版本列表") {
		t.Fatalf("只有按版本的发布说明页时说明列不出版本：%v", err)
	}
}
