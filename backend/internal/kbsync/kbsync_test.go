package kbsync

import (
	"context"
	"errors"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// 用本机的 git 建一个裸仓库，通过 git http-backend（CGI）提供 HTTP 访问，并要求 Basic 认证，
// 模拟“GitLab + 只读令牌”。本机没有 git 时跳过。

const testToken = "kbsync-test-token"

const testInventory = `{
  "version": 1,
  "projects": [{"id": "demo", "name": "演示项目", "environments": [
    {"id": "dev", "name": "开发环境", "timezone": "Asia/Tokyo", "hosts": [], "middlewares": []}
  ]}]
}`

var devLib = rag.Library{ProjectID: "demo", Environment: "dev"}

// gitRepo 是测试用的仓库：work 是工作目录，提交后推到 bare，服务器从 bare 读。
type gitRepo struct {
	t    *testing.T
	work string
	url  string
}

func (r *gitRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=测试", "-c", "user.email=test@example.com"}, args...)...)
	cmd.Dir = r.work
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *gitRepo) write(rel, content string) {
	r.t.Helper()
	p := filepath.Join(r.work, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *gitRepo) commit(msg string) string {
	r.git("add", "-A")
	r.git("commit", "-q", "-m", msg)
	r.git("push", "-q", "origin", "HEAD:main")
	return r.git("rev-parse", "HEAD")
}

func newGitRepo(t *testing.T) *gitRepo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("本机没有 git，跳过 Git 同步测试")
	}
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skip("读不到 git 的安装目录")
	}
	backend := filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("本机没有 git-http-backend")
	}
	root := t.TempDir()
	bare := filepath.Join(root, "docs.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", bare).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	work := filepath.Join(t.TempDir(), "work")
	if out, err := exec.Command("git", "init", "-q", "-b", "main", work).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	r := &gitRepo{t: t, work: work}
	r.git("remote", "add", "origin", bare)

	cgiHandler := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if _, pass, ok := req.BasicAuth(); !ok || pass != testToken {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		cgiHandler.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	r.url = srv.URL + "/docs.git"
	return r
}

// fakeNotifier 记下发出的通知。
type fakeNotifier struct {
	mu   sync.Mutex
	msgs []notify.Message
}

func (f *fakeNotifier) Dispatch(_ context.Context, _, _ string, m notify.Message) []notify.Delivery {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgs = append(f.msgs, m)
	return []notify.Delivery{{ChannelName: "运维群", Kind: "feishu"}}
}

type testEnv struct {
	ctx      context.Context
	svc      *Service
	kb       *rag.Service
	notifier *fakeNotifier
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	db := storagetest.GormKnowledge(t)
	sealer, err := secretbox.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kb := rag.NewService(rag.Options{DB: db, Queue: jobs.NewPGQueue(db), Sealer: sealer,
		Features: storage.Features{IterativeScan: false, AvoidParallelBuild: true}})
	inv, err := inventory.Parse([]byte(testInventory))
	if err != nil {
		t.Fatal(err)
	}
	n := &fakeNotifier{}
	// 队列传 nil：测试里直接调 Execute，不经过后台处理器。
	svc := NewService(db, kb, inv, n, nil, Config{WorkDir: t.TempDir(), PublicURL: "https://simpleops.example.com"})
	t.Setenv("KBSYNC_TEST_TOKEN", testToken)
	return &testEnv{ctx: context.Background(), svc: svc, kb: kb, notifier: n}
}

// sync 排一次手动同步并执行，返回结果。
func (e *testEnv) sync(t *testing.T, id uint) *Run {
	t.Helper()
	run, err := e.svc.Trigger(e.ctx, id, TriggerManual, "张三")
	if err != nil {
		t.Fatal(err)
	}
	return e.execute(t, run.ID)
}

func (e *testEnv) execute(t *testing.T, runID uint) *Run {
	t.Helper()
	if err := e.svc.Execute(e.ctx, runID); err != nil {
		t.Fatal(err)
	}
	var run Run
	if err := e.svc.db.First(&run, runID).Error; err != nil {
		t.Fatal(err)
	}
	return &run
}

func counts(r *Run) [7]int {
	return [7]int{r.CreatedCount, r.UpdatedCount, r.DeletedCount, r.UnchangedCount, r.SkippedCount, r.FailedCount, r.IgnoredCount}
}

func TestSyncLifecycle(t *testing.T) {
	repo := newGitRepo(t)
	e := newTestEnv(t)
	repo.write("设计/网络.md", "# 网络设计\n\nVPC 10.0.0.0/16，三个子网。\n")
	repo.write("设计/旧方案.txt", "旧的方案，准备删掉。\n")
	repo.write("参数/vpc.csv", "名称,值\nvpc_cidr,10.0.0.0/16\n")
	repo.write("scripts/deploy.sh", "#!/bin/sh\necho deploy\n")
	repo.write("图/logo.png", "\x89PNG\r\n\x1a\nnot really")
	repo.write(".gitlab-ci.yml", "stages: [test]\n")
	first := repo.commit("初始")

	src, run, err := e.svc.Create(e.ctx, devLib, Input{
		NewFolder: "设计资料", RepoURL: repo.url, CredentialRef: "env:KBSYNC_TEST_TOKEN", NotifyMode: NotifyAlways,
	}, "张三")
	if err != nil {
		t.Fatal(err)
	}
	if run == nil || run.Status != RunQueued || run.Trigger != TriggerManual {
		t.Fatalf("绑定后应马上排一次同步: %+v", run)
	}
	if src.Name != "docs" || src.FolderName != "" && src.FolderName != "设计资料" {
		t.Fatalf("默认名称用仓库名: %q", src.Name)
	}
	if src.NextRunAt == nil || src.Schedule.Every != "day" || src.Schedule.Time != "03:00" {
		t.Fatalf("默认每天 03:00: %+v %v", src.Schedule, src.NextRunAt)
	}
	if _, err := e.svc.Trigger(e.ctx, src.ID, TriggerManual, "李四"); !errors.Is(err, ErrBusy) {
		t.Fatalf("同一来源同时只能有一次同步: %v", err)
	}

	got := e.execute(t, run.ID)
	if got.Status != RunDone || got.CommitSHA != first {
		t.Fatalf("第一次同步: %+v", got)
	}
	// 新增 3（两篇设计 + 参数表），不收 3（脚本、图片、隐藏文件）
	if c := counts(got); c != [7]int{3, 0, 0, 0, 0, 0, 3} {
		t.Fatalf("第一次同步计数: %v %+v", c, got.Items)
	}

	// 文件夹结构和仓库一致，子文件夹也标成同步来的；文档是 git 来源、只读。
	folders, _ := e.kb.ListFolders(e.ctx, devLib)
	names := map[string]*uint{}
	for _, f := range folders {
		names[f.Name] = f.SyncSourceID
	}
	for _, n := range []string{"设计资料", "设计", "参数"} {
		if id := names[n]; id == nil || *id != src.ID {
			t.Fatalf("文件夹 %s 应该标成来源 %d: %+v", n, src.ID, names)
		}
	}
	if _, ok := names["scripts"]; ok {
		t.Fatal("没收的文件不该建文件夹")
	}
	var netDoc uint
	for _, it := range got.Items {
		if it.Path == "设计/网络.md" {
			netDoc = it.DocumentID
		}
	}
	doc, err := e.kb.GetDocument(e.ctx, netDoc)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Origin != rag.OriginGit || !strings.HasSuffix(doc.OriginRef, ":设计/网络.md") || doc.Title != "网络" {
		t.Fatalf("文档来源: %+v", doc.Document)
	}
	if synced, _ := e.kb.SyncedDocument(e.ctx, netDoc); synced == nil || *synced != src.ID {
		t.Fatal("文档应在同步文件夹里")
	}
	info, err := e.svc.DocumentInfo(e.ctx, netDoc)
	if err != nil || info == nil {
		t.Fatalf("文档的 Git 信息: %v %v", info, err)
	}
	wantLink := strings.TrimSuffix(repo.url, ".git") + "/-/blob/" + first + "/%E8%AE%BE%E8%AE%A1/%E7%BD%91%E7%BB%9C.md"
	if info.Link != wantLink || info.Path != "设计/网络.md" || info.Commit != first {
		t.Fatalf("Git 链接: %+v\n想要 %s", info, wantLink)
	}

	// 通知：每次都通知；不带仓库地址。
	if len(e.notifier.msgs) != 1 {
		t.Fatalf("应发 1 条通知: %d", len(e.notifier.msgs))
	}
	m := e.notifier.msgs[0]
	if !strings.HasPrefix(m.Title, "[SimpleOps 知识库同步][成功]") || strings.Contains(m.Title+m.Body+m.Intro, "127.0.0.1") {
		t.Fatalf("通知: %+v", m)
	}
	for _, f := range m.Fields {
		if strings.Contains(f.Value, "127.0.0.1") || strings.Contains(f.Value, "http") {
			t.Fatalf("通知不能带仓库地址: %+v", f)
		}
	}

	// 提交没变：不下载，全部算没变。
	got = e.sync(t, src.ID)
	if c := counts(got); got.Status != RunDone || c != [7]int{0, 0, 0, 3, 0, 0, 0} {
		t.Fatalf("提交没变: %v %+v", c, got)
	}

	// 改 1、删 1、增 1。
	repo.write("设计/网络.md", "# 网络设计\n\nVPC 10.1.0.0/16，改成四个子网。\n")
	repo.git("rm", "-q", "设计/旧方案.txt")
	repo.write("参数/新表.md", "| 参数 | 值 |\n|---|---|\n| port | 8080 |\n")
	second := repo.commit("改设计")
	got = e.sync(t, src.ID)
	if c := counts(got); got.Status != RunDone || got.CommitSHA != second || c != [7]int{1, 1, 1, 1, 0, 0, 3} {
		t.Fatalf("增 1 改 1 删 1: %v %+v", c, got.Items)
	}
	doc, _ = e.kb.GetDocument(e.ctx, netDoc)
	if doc.Version == nil || doc.Version.VersionNo != 2 || !strings.Contains(doc.Version.Content, "四个子网") {
		t.Fatalf("改过的文件应存成第 2 版: %+v", doc.Version)
	}
	trash, _ := e.kb.ListTrash(e.ctx, devLib)
	if len(trash) != 1 || trash[0].Title != "旧方案" {
		t.Fatalf("删掉的文件应进回收站: %+v", trash)
	}
	info, _ = e.svc.DocumentInfo(e.ctx, netDoc)
	if info.Commit != second {
		t.Fatalf("链接应固定到新提交: %+v", info)
	}

	// 勾上“也收代码”：下次逐个重新比对，脚本也收进来。
	srcNow, _ := e.svc.Get(e.ctx, src.ID)
	in := inputOf(srcNow)
	in.IncludeCode = true
	if _, err := e.svc.Update(e.ctx, src.ID, in, "张三"); err != nil {
		t.Fatal(err)
	}
	got = e.sync(t, src.ID)
	if c := counts(got); c != [7]int{1, 0, 0, 3, 0, 0, 2} {
		t.Fatalf("也收代码: %v %+v", c, got.Items)
	}

	// 令牌不对：整次失败，按“每次都通知”发失败通知，原因说清楚。
	t.Setenv("KBSYNC_TEST_TOKEN", "wrong")
	got = e.sync(t, src.ID)
	if got.Status != RunFailed || !strings.Contains(got.Error, "令牌") {
		t.Fatalf("令牌不对应失败: %+v", got)
	}
	last := e.notifier.msgs[len(e.notifier.msgs)-1]
	if !strings.Contains(last.Title, "[失败]") || last.Level != notify.LevelCritical {
		t.Fatalf("失败通知: %+v", last)
	}
	srcNow, _ = e.svc.Get(e.ctx, src.ID)
	if srcNow.LastStatus != RunFailed || srcNow.LastCommit != second || srcNow.Documents != 4 {
		t.Fatalf("失败不改上次成功的提交: %+v", srcNow)
	}

	// 解除绑定（不删文档）：文件夹变回普通的，文档留着。
	if _, moved, err := e.svc.Delete(e.ctx, src.ID, false, "张三"); err != nil || moved != 0 {
		t.Fatalf("解除绑定: %v %d", err, moved)
	}
	if synced, _ := e.kb.SyncedDocument(e.ctx, netDoc); synced != nil {
		t.Fatal("解除后文档不再只读")
	}
	if _, err := e.kb.GetDocument(e.ctx, netDoc); err != nil {
		t.Fatal("解除绑定不删文档")
	}
	if _, err := e.svc.Get(e.ctx, src.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("来源应删掉")
	}
}

func inputOf(s *Source) Input {
	enabled := s.Enabled
	return Input{Name: s.Name, RepoURL: s.RepoURL, Branch: s.Branch, Path: s.Path, Platform: s.Platform,
		IncludeCode: s.IncludeCode, Username: s.Username, CredentialRef: s.CredentialRef, Schedule: s.Schedule,
		NotifyMode: s.NotifyMode, NotifyEnvironment: s.NotifyEnvironment, Enabled: &enabled}
}

func TestSyncSubdirAndUnbindTrash(t *testing.T) {
	repo := newGitRepo(t)
	e := newTestEnv(t)
	repo.write("docs/设计/a.md", "# A\n")
	repo.write("docs/b.md", "# B\n")
	repo.write("src/main.go", "package main\n")
	repo.commit("初始")

	// 目录不存在：失败，说明原因；默认“只在失败时通知”会发。
	src, run, err := e.svc.Create(e.ctx, devLib, Input{NewFolder: "文档", RepoURL: repo.url, Path: "/nope/",
		CredentialRef: "env:KBSYNC_TEST_TOKEN"}, "张三")
	if err != nil {
		t.Fatal(err)
	}
	got := e.execute(t, run.ID)
	if got.Status != RunFailed || !strings.Contains(got.Error, "没有目录 nope") {
		t.Fatalf("目录不存在: %+v", got)
	}
	if len(e.notifier.msgs) != 1 {
		t.Fatal("失败时应通知")
	}

	in := inputOf(src)
	in.Path = "docs"
	if _, err := e.svc.Update(e.ctx, src.ID, in, "张三"); err != nil {
		t.Fatal(err)
	}
	got = e.sync(t, src.ID)
	if c := counts(got); got.Status != RunDone || c != [7]int{2, 0, 0, 0, 0, 0, 0} {
		t.Fatalf("只同步 docs 目录: %v %+v", c, got)
	}
	if len(e.notifier.msgs) != 1 {
		t.Fatal("成功时不通知")
	}
	if !strings.Contains(got.NotifyResult, "没有发送") {
		t.Fatalf("没发通知也写原因: %q", got.NotifyResult)
	}
	info, _ := e.svc.DocumentInfo(e.ctx, got.Items[0].DocumentID)
	if info == nil || !strings.HasPrefix(info.Path, "docs/") || !strings.Contains(info.Link, "/docs/") {
		t.Fatalf("链接要带上仓库目录: %+v", info)
	}

	// 解除绑定并把文档移进回收站。
	if _, moved, err := e.svc.Delete(e.ctx, src.ID, true, "张三"); err != nil || moved != 2 {
		t.Fatalf("解除并删文档: %v %d", err, moved)
	}
	if trash, _ := e.kb.ListTrash(e.ctx, devLib); len(trash) != 2 {
		t.Fatalf("回收站应有 2 篇: %d", len(trash))
	}
}

func TestBindRules(t *testing.T) {
	e := newTestEnv(t)
	ctx := e.ctx
	folder, _ := e.kb.CreateFolder(ctx, devLib, nil, "手动资料", "张三")
	if _, err := e.kb.CreateDocument(ctx, rag.DocumentInput{ProjectID: "demo", Environment: "dev", FolderID: &folder.ID,
		Title: "手写", Content: "内容"}); err != nil {
		t.Fatal(err)
	}
	_, _, err := e.svc.Create(ctx, devLib, Input{FolderID: &folder.ID, RepoURL: "https://git.example.com/a/b.git"}, "张三")
	if err == nil || !strings.Contains(err.Error(), "已经有 1 篇文档") {
		t.Fatalf("不能绑定有文档的文件夹: %v", err)
	}
	var n int64
	e.svc.db.Model(&Source{}).Count(&n)
	if n != 0 {
		t.Fatal("绑定失败不留来源记录")
	}

	empty, _ := e.kb.CreateFolder(ctx, devLib, nil, "空", "张三")
	src, _, err := e.svc.Create(ctx, devLib, Input{FolderID: &empty.ID, RepoURL: "https://git.example.com/a/b.git",
		Schedule: Schedule{Every: EveryManual}}, "张三")
	if err != nil {
		t.Fatal(err)
	}
	if src.NextRunAt != nil {
		t.Fatal("只手动同步没有下次时间")
	}
	if _, _, err := e.svc.Create(ctx, devLib, Input{FolderID: &empty.ID, RepoURL: "https://git.example.com/a/c.git"}, "张三"); err == nil {
		t.Fatal("一个文件夹只能绑一个来源")
	}
	if has, _ := e.kb.TreeHasSynced(ctx, empty.ID); !has {
		t.Fatal("绑定的文件夹应算同步来的")
	}

	bad := []Input{
		{NewFolder: "x", RepoURL: "git@git.example.com:a/b.git"},
		{NewFolder: "x", RepoURL: "https://user:tok@git.example.com/a/b.git"},
		{NewFolder: "x", RepoURL: "https://git.example.com/a/b.git", Path: "../etc"},
		{NewFolder: "x", RepoURL: "https://git.example.com/a/b.git", Branch: "-x"},
		{NewFolder: "x", RepoURL: "https://git.example.com/a/b.git", CredentialRef: "明文令牌"},
		{NewFolder: "x", RepoURL: "https://git.example.com/a/b.git", Schedule: Schedule{Every: "hours", Time: "03:00"}},
		{NewFolder: "x", RepoURL: "https://git.example.com/a/b.git", NotifyMode: "sometimes"},
		{RepoURL: "https://git.example.com/a/b.git"},
	}
	for i, in := range bad {
		if _, _, err := e.svc.Create(ctx, devLib, in, "张三"); err == nil {
			t.Errorf("第 %d 个应拒绝: %+v", i, in)
		}
	}
}

func TestDispatchDue(t *testing.T) {
	e := newTestEnv(t)
	ctx := e.ctx
	src, run, err := e.svc.Create(ctx, devLib, Input{NewFolder: "定时", RepoURL: "https://git.example.com/a/b.git"}, "张三")
	if err != nil {
		t.Fatal(err)
	}
	// 第一次同步还在排队：到点也不再排。
	past := time.Now().Add(-2 * time.Hour)
	e.svc.db.Model(&Source{}).Where("id = ?", src.ID).Update("next_run_at", past)
	if n, err := e.svc.DispatchDue(ctx); err != nil || n != 0 {
		t.Fatalf("有排队中的同步时不再排: %d %v", n, err)
	}
	e.svc.db.Model(&Run{}).Where("id = ?", run.ID).Update("status", RunDone)
	e.svc.db.Model(&Source{}).Where("id = ?", src.ID).Update("next_run_at", past)
	if n, err := e.svc.DispatchDue(ctx); err != nil || n != 1 {
		t.Fatalf("到点应排一次: %d %v", n, err)
	}
	var runs []Run
	e.svc.db.Where("source_id = ?", src.ID).Order("id").Find(&runs)
	if len(runs) != 2 || runs[1].Trigger != TriggerCatchup || runs[1].Status != RunQueued {
		t.Fatalf("停机错过两小时算补跑: %+v", runs)
	}
	got, _ := e.svc.Get(ctx, src.ID)
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	if got.NextRunAt == nil || !got.NextRunAt.After(time.Now()) || got.NextRunAt.In(tokyo).Format("15:04") != "03:00" {
		t.Fatalf("下次按环境时区 03:00: %v", got.NextRunAt)
	}
	if n, _ := e.svc.DispatchDue(ctx); n != 0 {
		t.Fatal("没到点不排")
	}
}

func TestPureHelpers(t *testing.T) {
	src := Source{RepoURL: "https://github.com/acme/docs.git", Path: "设计"}
	if l := src.WebLink("abc", "a b.md"); l != "https://github.com/acme/docs/blob/abc/%E8%AE%BE%E8%AE%A1/a%20b.md" {
		t.Errorf("GitHub 链接: %s", l)
	}
	src = Source{RepoURL: "https://gitea.example.com/acme/docs"}
	if l := src.WebLink("abc", "x.md"); l != "https://gitea.example.com/acme/docs/src/commit/abc/x.md" {
		t.Errorf("Gitea 链接: %s", l)
	}
	src = Source{RepoURL: "http://192.0.2.10/acme/docs.git", Platform: PlatformNone}
	if l := src.WebLink("abc", "x.md"); l != "" {
		t.Errorf("选了不生成就没有链接: %s", l)
	}
	for p, want := range map[string]bool{
		"a.md": true, "b.docx": true, "c.xlsx": true, "d.pptx": true, "e.pdf": true, "f.csv": true, "g.txt": true,
		"h.drawio": true, "i.drawio.png": true, "j.vsdx": true,
		"k.go": false, "l.sh": false, "m.png": false, "n.zip": false, "o.doc": false, "Makefile": false,
	} {
		if got := wanted(p, false); got != want {
			t.Errorf("wanted(%s) = %v", p, got)
		}
	}
	if !wanted("k.go", true) || wanted("m.png", true) {
		t.Error("勾上收代码后收代码，图片仍不收")
	}
	var s Schedule
	if err := s.Validate(); err != nil || s.Every != "day" || s.Time != "03:00" {
		t.Errorf("空的同步时间用默认: %+v %v", s, err)
	}
	s = Schedule{Every: "week", Time: "02:30", Weekdays: []int{7, 1, 1}}
	if err := s.Validate(); err != nil || len(s.Weekdays) != 2 || s.Describe() != "每周周一、周日 02:30" {
		t.Errorf("每周: %+v %v %s", s, err, s.Describe())
	}
}

// TestExplainNetworkErrors：连不上、不是 Git 仓库时给的说明不带原始网址（网址和解析服务器 IP 不进错误）。
func TestExplainNetworkErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 网页服务器（返回 HTML，不是 Git 数据）
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html><html><body>hello</body></html>"))
	}))
	defer web.Close()
	_, err := remoteHead(ctx, &Source{RepoURL: web.URL + "/a/b.git", Branch: "main"})
	if err == nil || !strings.Contains(err.Error(), "不是 Git 仓库") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("网页地址的说明不对：%v", err)
	}

	// 关掉的端口（拒绝连接）
	closed := httptest.NewServer(http.NotFoundHandler())
	addr := closed.URL
	closed.Close()
	_, err = remoteHead(ctx, &Source{RepoURL: addr + "/a/b.git", Branch: "main"})
	if err == nil || !strings.Contains(err.Error(), "拒绝连接") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("拒绝连接的说明不对：%v", err)
	}
}
