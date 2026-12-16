package dbswitch

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/kbstore"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// 分项填写时拼出的连接串：密码里的特殊字符要转义，主机里不能混进路径。
func TestInputConnString(t *testing.T) {
	conn, err := Input{Host: "10.0.0.5", Database: "simpleops", User: "soa", Password: "p@ss:w/rd?#"}.ConnString()
	if err != nil {
		t.Fatal(err)
	}
	d, err := Describe(conn)
	if err != nil || d.Target != "10.0.0.5:5432/simpleops" || d.User != "soa" || d.password != "p@ss:w/rd?#" {
		t.Fatalf("拼出来的连接串解析不对：%v %+v", err, d)
	}
	if !strings.Contains(conn, "sslmode=prefer") {
		t.Fatalf("默认 sslmode=prefer：%s", conn)
	}
	for _, in := range []Input{
		{Database: "a", User: "u"},
		{Host: "db/evil", Database: "a", User: "u"},
		{Host: "h", Database: "a"},
		{Host: "h", Database: "a", User: "u", Port: 70000},
		{Host: "h", Database: "a", User: "u", SSLMode: "bogus"},
		{URL: "not a url"},
	} {
		if _, err := in.ConnString(); err == nil {
			t.Fatalf("应该拒绝：%+v", in)
		}
	}
	if _, err := (Input{URL: "postgres://u:secret@h:6543/db?sslmode=disable"}).ConnString(); err != nil {
		t.Fatal(err)
	}
	// 库名不填：用 Agent 自己的库名（没有时连接会自动建）。
	for _, in := range []Input{{Host: "h", User: "u"}, {URL: "postgres://u:secret@h:6543?sslmode=disable"}} {
		conn, err := in.ConnString()
		if err != nil {
			t.Fatal(err)
		}
		if d, err := Describe(conn); err != nil || d.Database != storage.AgentDatabase {
			t.Fatalf("不填库名应该用 %s：%v %+v", storage.AgentDatabase, err, d)
		}
	}
	// 解析失败的提示里不能带出连接串原文（里面有密码）。
	_, err = Describe("postgres://u:topsecret@[bad")
	if err == nil || strings.Contains(err.Error(), "topsecret") {
		t.Fatalf("解析失败的提示不能带密码：%v", err)
	}
}

func TestScrubRemovesPassword(t *testing.T) {
	conn := "postgres://u:Sup3rSecret@h:5432/db"
	got := Scrub("连不上 postgres://u:Sup3rSecret@h:5432/db：password Sup3rSecret wrong", conn)
	if strings.Contains(got, "Sup3rSecret") {
		t.Fatalf("没去掉密码：%s", got)
	}
}

// 存地址：文件 600、连接串加密；没换过时用安装时的，换过时用换过的。
func TestStoreResolveAndSeal(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	install := func() (string, error) { return "postgres://inst:pw1@127.0.0.1:5432/simpleops", nil }
	st, _ := store.Load()
	conn, addr, err := store.Resolve(st, install)
	if err != nil || !addr.Install || conn != "postgres://inst:pw1@127.0.0.1:5432/simpleops" || addr.Target != "127.0.0.1:5432/simpleops" {
		t.Fatalf("没换过时应该用安装时的：%v %+v", err, addr)
	}
	if _, err := os.Stat(filepath.Join(dir, "secret.key")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("没换过地址时不应该生成 secret.key：%v", err)
	}

	sealed, err := store.Seal("postgres://new:pw-new-123@db.example:6432/soa")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(func(st *State) error { st.Active = &sealed; return nil }); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(store.Path())
	if strings.Contains(string(raw), "pw-new-123") || !strings.Contains(string(raw), "db.example:6432/soa") {
		t.Fatalf("状态文件里只能有加密的连接串：%s", raw)
	}
	if fi, _ := os.Stat(store.Path()); fi.Mode().Perm() != 0o600 {
		t.Fatalf("状态文件权限应该 600：%v", fi.Mode())
	}
	st, _ = store.Load()
	conn, addr, err = store.Resolve(st, install)
	if err != nil || addr.Install || conn != "postgres://new:pw-new-123@db.example:6432/soa" {
		t.Fatalf("换过时应该用换过的：%v %+v", err, addr)
	}
	// 换了 secret.key（例如数据目录被重装）就解不开：说清楚怎么回到安装时的地址。
	os.WriteFile(filepath.Join(dir, "secret.key"), make([]byte, 32), 0o600)
	store2, _ := NewStore(dir)
	if _, _, err := store2.Resolve(st, install); err == nil || !strings.Contains(err.Error(), "switch-db.sh install") {
		t.Fatalf("解不开时要提示 switch-db.sh install：%v", err)
	}
}

// 启动时试新地址：成功 → 变成现在的地址、原来的留作上一个；失败 → 记原因（不含密码）、换回原来的；
// 试到一半程序退出 → 下次启动不再试。
func TestStartupTrialCommitFailAndCrash(t *testing.T) {
	dir := t.TempDir()
	store, _ := NewStore(dir)
	install := func() (string, error) { return "postgres://inst:pw1@127.0.0.1:5432/simpleops", nil }
	stage := func(conn string) {
		to, err := store.Seal(conn)
		if err != nil {
			t.Fatal(err)
		}
		store.Update(func(st *State) error {
			st.Trial = &Trial{To: to, Kind: KindSwitch, By: "SimpleOps", IP: "10.1.1.1", At: time.Now()}
			return nil
		})
	}

	// 1. 成功
	stage("postgres://b:pw-b-secret@db-b:5432/soa")
	s, err := Prepare(store, install)
	if err != nil || s.Trial == nil || s.Conn != "postgres://b:pw-b-secret@db-b:5432/soa" {
		t.Fatalf("有待试的地址时先用它：%v %+v", err, s)
	}
	if st, _ := store.Load(); st.Trial.Attempts != 1 {
		t.Fatalf("试之前要把次数记成 1：%+v", st.Trial)
	}
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	st, _ := store.Load()
	if st.Trial != nil || st.Active == nil || st.Active.Target != "db-b:5432/soa" || st.Active.By != "SimpleOps" ||
		st.Previous == nil || !st.Previous.Install || st.Last == nil || !st.Last.OK || st.Last.Logged {
		t.Fatalf("成功后的状态不对：%+v", st)
	}
	if r := s.Unlogged(); r == nil || r.From != "127.0.0.1:5432/simpleops" || r.To != "db-b:5432/soa" {
		t.Fatalf("结果要等写进操作日志：%+v", r)
	}
	s.MarkLogged()
	if s.Unlogged() != nil {
		t.Fatal("写过日志就不再写")
	}

	// 2. 失败：自动换回 db-b，原因里没有密码
	stage("postgres://c:pw-c-secret@db-c:5432/soa")
	s, _ = Prepare(store, install)
	s.Fail(errors.New("连不上数据库 db-c:5432/soa：password pw-c-secret rejected"))
	if s.Trial != nil || s.Conn != "postgres://b:pw-b-secret@db-b:5432/soa" {
		t.Fatalf("失败后要回到原来的地址：%+v", s)
	}
	st, _ = store.Load()
	if st.Trial != nil || st.Active.Target != "db-b:5432/soa" || st.Last.OK || strings.Contains(st.Last.Message, "pw-c-secret") ||
		!strings.Contains(st.Last.Message, "连不上") {
		t.Fatalf("失败后的状态不对：%+v / %+v", st, st.Last)
	}

	// 3. 试到一半程序退出：下次启动直接换回，不再试
	stage("postgres://d:pw@db-d:5432/soa")
	if _, err := Prepare(store, install); err != nil { // 第一次：记了次数，然后“崩了”
		t.Fatal(err)
	}
	s, _ = Prepare(store, install)
	if s.Trial != nil || s.Addr.Target != "db-b:5432/soa" || !strings.Contains(s.Notice, "中途退出") {
		t.Fatalf("上次试到一半退出了，这次不应该再试：%+v", s)
	}

	// 4. 换回上一个：上一个是安装时的地址，成功后 active 清空、上一个变成 db-b
	st, _ = store.Load()
	store.Update(func(st *State) error {
		st.Trial = &Trial{To: *st.Previous, Kind: KindBack, By: "SimpleOps", At: time.Now()}
		return nil
	})
	s, _ = Prepare(store, install)
	if s.Conn != "postgres://inst:pw1@127.0.0.1:5432/simpleops" {
		t.Fatalf("换回安装时的地址：%s", s.Conn)
	}
	s.Commit()
	st, _ = store.Load()
	if st.Active != nil || st.Previous == nil || st.Previous.Target != "db-b:5432/soa" || st.Last.Kind != KindBack {
		t.Fatalf("换回上一个后的状态不对：%+v", st)
	}
}

// ---- 下面的测试要真的 PostgreSQL（SIMPLEOPS_TEST_DATABASE_URL）----

// schemaConn 在测试库里新建一个 schema，返回只看这个 schema 的连接串（search_path 写在连接串里，
// 和客户给一个单独的库效果一样）。populate 为 true 时建好 SimpleOps Agent 的全部表。
func schemaConn(t *testing.T, populate bool) string {
	t.Helper()
	if populate {
		return schemaConnWith(t, &storage.AgentSet)
	}
	return schemaConnWith(t, nil)
}

// schemaConnWith 同 schemaConn，set 不为空时建好这套迁移脚本的表。
func schemaConnWith(t *testing.T, set *storage.Set) string {
	t.Helper()
	base := os.Getenv(storagetest.EnvURL)
	if base == "" {
		t.Skipf("没有设置 %s", storagetest.EnvURL)
	}
	ctx := context.Background()
	admin, err := storage.Open(ctx, base, storage.Options{MaxOpenConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	admin.SQL.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS vector SCHEMA public`)
	b := make([]byte, 5)
	rand.Read(b)
	schema := "sw_" + hex.EncodeToString(b)
	if _, err := admin.SQL.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if a, err := storage.Open(context.Background(), base, storage.Options{MaxOpenConns: 1}); err == nil {
			a.SQL.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
			a.Close()
		}
	})
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	conn := base + sep + "search_path=" + url.QueryEscape(schema+",public")
	if set != nil {
		db, err := storage.Open(ctx, conn, storage.Options{MaxOpenConns: 2})
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := set.Migrate(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	return conn
}

func openConn(t *testing.T, conn string) *storage.Database {
	t.Helper()
	db, err := storage.Open(context.Background(), conn, storage.Options{MaxOpenConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestProbeEmptySimpleOpsOtherAndSame(t *testing.T) {
	ctx := context.Background()
	curConn := schemaConn(t, true)
	cur := Current{DB: openConn(t, curConn), Conn: curConn}
	sealer, err := secretbox.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// 空库：能换，换过去时执行全部迁移脚本。
	empty := RunProbe(ctx, schemaConn(t, false), cur, sealer)
	if !empty.OK || !empty.Connected || empty.Contents.Kind != ContentsEmpty || empty.Schema.Pending != empty.Schema.Latest || empty.Same != "" {
		t.Fatalf("空库：%+v", empty)
	}

	// 已有 SimpleOps 数据的库：数清楚有什么；Key 是另一台 Agent 加密的就解不开。
	otherConn := schemaConn(t, true)
	other := openConn(t, otherConn)
	otherSealer, _ := secretbox.New(t.TempDir())
	cipher, _ := otherSealer.Seal("sk-other-agent")
	other.SQL.ExecContext(ctx, `INSERT INTO users (username, display_name, role, password_hash, is_root) VALUES ('SimpleOps', '', 'admin', 'x', true)`)
	other.SQL.ExecContext(ctx, `INSERT INTO model_profiles (name, provider, base_url, model, api_key_cipher) VALUES ('ds', 'deepseek', 'https://api.deepseek.com', 'deepseek-chat', $1)`, cipher)
	p := RunProbe(ctx, otherConn, cur, sealer)
	if !p.OK || p.Contents.Kind != ContentsSimpleOps || p.Contents.Users != 1 || p.Schema.Pending != 0 {
		t.Fatalf("已有 SimpleOps 数据的库：%+v", p)
	}
	if p.Keys.Total != 1 || p.Keys.Readable != 0 {
		t.Fatalf("另一台 Agent 加密的 Key 应该解不开：%+v", p.Keys)
	}
	if p2 := RunProbe(ctx, otherConn, cur, otherSealer); p2.Keys.Readable != 1 {
		t.Fatalf("同一个 secret.key 应该能解开：%+v", p2.Keys)
	}

	// 别的程序的库：有同名的表就不能换，没有就只提醒。
	clashConn := schemaConn(t, false)
	openConn(t, clashConn).SQL.ExecContext(ctx, `CREATE TABLE users (id int)`)
	if p := RunProbe(ctx, clashConn, cur, sealer); p.OK || p.Contents.Kind != ContentsOther || len(p.Contents.Clashes) != 1 {
		t.Fatalf("有同名表应该拒绝：%+v", p)
	}
	foreignConn := schemaConn(t, false)
	openConn(t, foreignConn).SQL.ExecContext(ctx, `CREATE TABLE orders (id int)`)
	if p := RunProbe(ctx, foreignConn, cur, sealer); !p.OK || p.Contents.Kind != ContentsOther || len(p.Problems) == 0 {
		t.Fatalf("别的程序的表只提醒：%+v", p)
	}

	// 现在这个库：连接串一模一样就不用换；换个写法连同一个库（例如 VIP）可以换，数据不变。
	if p := RunProbe(ctx, curConn, cur, sealer); p.OK || p.Same != "identical" {
		t.Fatalf("一模一样的地址：%+v", p)
	}
	if p := RunProbe(ctx, curConn+"&application_name=via-vip", cur, sealer); !p.OK || p.Same != "database" {
		t.Fatalf("同一个库换个连法：%+v", p)
	}

	// 连不上：说明原因，不带密码。
	bad := RunProbe(ctx, "postgres://nobody:Very-Secret-9@127.0.0.1:1/x?sslmode=disable&connect_timeout=2", cur, sealer)
	if bad.OK || bad.Connected || len(bad.Problems) != 1 || strings.Contains(bad.Problems[0].Message, "Very-Secret-9") {
		t.Fatalf("连不上：%+v", bad)
	}
}

// 知识库平台换库：按它自己的迁移脚本看表结构；Agent 的库和知识库平台的库互相不能换过去。
func TestProbeKnowledgePlatform(t *testing.T) {
	ctx := context.Background()
	kb := Program{Name: "SimpleOps Knowledge", Database: storage.KnowledgeDatabase, NeedVector: true, Set: kbstore.Migrations}
	curConn := schemaConnWith(t, &kbstore.Migrations)
	cur := Current{DB: openConn(t, curConn), Conn: curConn}

	empty := RunProbeFor(ctx, kb, schemaConn(t, false), cur, nil)
	if !empty.OK || empty.Contents.Kind != ContentsEmpty || empty.Schema.Latest == 0 || empty.Schema.Pending != empty.Schema.Latest {
		t.Fatalf("空库：%+v", empty)
	}
	if empty.VectorVersion == "" {
		t.Fatalf("知识库平台要报告 pgvector 版本：%+v", empty)
	}

	otherKB := schemaConnWith(t, &kbstore.Migrations)
	openConn(t, otherKB).SQL.ExecContext(ctx, `INSERT INTO users (username, display_name, role, password_hash, is_root) VALUES ('SimpleOps', '', 'admin', 'x', true)`)
	p := RunProbeFor(ctx, kb, otherKB, cur, nil)
	if !p.OK || p.Contents.Kind != ContentsSimpleOps || p.Contents.Users != 1 || p.Schema.Pending != 0 {
		t.Fatalf("已有知识库平台数据的库：%+v", p)
	}

	agentConn := schemaConn(t, true)
	if p := RunProbeFor(ctx, kb, agentConn, cur, nil); p.OK || p.Contents.Sibling == "" {
		t.Fatalf("Agent 的库不能给知识库平台用：%+v", p)
	}
	agentCur := Current{DB: openConn(t, agentConn), Conn: agentConn}
	if p := RunProbe(ctx, otherKB, agentCur, nil); p.OK || p.Contents.Sibling == "" {
		t.Fatalf("知识库平台的库不能给 Agent 用：%+v", p)
	}
}

// 切换：等正在进行的工作（这里 2 秒后做完）→ 记下 trial → 重启；切换期间再点一次会被拒绝。
func TestSwitcherDrainsThenRestarts(t *testing.T) {
	store, _ := NewStore(t.TempDir())
	var busy atomic.Int32
	busy.Store(2)
	restarted := make(chan struct{})
	sw := &Switcher{
		Store: store, Install: func() (string, error) { return "postgres://i@h/db", nil },
		Busy: func(context.Context) (int, int) {
			n := int(busy.Add(-1))
			if n < 0 {
				n = 0
			}
			return n, 0
		},
		Restart: func() { close(restarted) },
	}
	conn, to, err := sw.Candidate("", Input{URL: "postgres://u:pw-x@new-host:5432/soa"})
	if err != nil {
		t.Fatal(err)
	}
	if err := sw.Begin(KindSwitch, conn, to, "SimpleOps", "10.0.0.9"); err != nil {
		t.Fatal(err)
	}
	if !sw.Switching() {
		t.Fatal("开始后应该是切换中")
	}
	if err := sw.Begin(KindSwitch, conn, to, "SimpleOps", ""); !errors.Is(err, ErrBusy) {
		t.Fatalf("切换中再点应该拒绝：%v", err)
	}
	select {
	case <-restarted:
	case <-time.After(5 * time.Second):
		t.Fatal("工作做完后应该重启")
	}
	st, _ := store.Load()
	if st.Trial == nil || st.Trial.To.Target != "new-host:5432/soa" || st.Trial.IP != "10.0.0.9" || st.Trial.To.Sealed == "" {
		t.Fatalf("重启前要记下 trial：%+v", st.Trial)
	}
	if sw.Progress().Phase != PhaseRestarting {
		t.Fatalf("进度：%+v", sw.Progress())
	}
	if _, _, err := sw.Candidate("previous", Input{}); !errors.Is(err, ErrNoPrevious) {
		t.Fatalf("没换过时没有上一个：%v", err)
	}
}
