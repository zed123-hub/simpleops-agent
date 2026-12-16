package dbsetup

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/dbswitch"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

func TestLoginOnlyDefaultAdminAndLocks(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	s := &Service{now: func() time.Time { return now }}

	for i := 0; i < maxFails; i++ {
		if _, err := s.Login(access.RootUsername, "wrong", "10.0.0.1"); !errors.Is(err, ErrBadLogin) {
			t.Fatalf("第 %d 次错密码应该是 ErrBadLogin，得到 %v", i+1, err)
		}
	}
	// 连错 5 次以后，正确的密码也要等锁过期。
	if _, err := s.Login(access.RootUsername, access.DefaultRootPassword, "10.0.0.1"); !errors.Is(err, ErrLocked) {
		t.Fatalf("应该被锁住，得到 %v", err)
	}
	// 别的来源不受影响；用户名不分大小写。
	token, err := s.Login("simpleops", access.DefaultRootPassword, "10.0.0.2")
	if err != nil || !s.Authorized(token) {
		t.Fatalf("默认管理员应该能登录：%v", err)
	}
	if s.Authorized("setup_bogus") || s.Authorized("") {
		t.Fatal("乱写的令牌不应该通过")
	}
	now = now.Add(lockFor + time.Second)
	if _, err := s.Login(access.RootUsername, access.DefaultRootPassword, "10.0.0.1"); err != nil {
		t.Fatalf("锁过期后应该能登录：%v", err)
	}
	// 登录令牌 2 小时过期；安装令牌一直有效。
	s.InstallToken = "install-token"
	now = now.Add(sessionLife + time.Minute)
	if s.Authorized(token) {
		t.Fatal("过期的登录令牌不应该通过")
	}
	if !s.Authorized("install-token") {
		t.Fatal("安装令牌应该通过")
	}
}

func TestWithDatabase(t *testing.T) {
	cases := map[string]string{
		"postgres://u:p@db:5432?sslmode=disable":      "postgres://u:p@db:5432/simpleops?sslmode=disable",
		"postgres://u:p@db:5432/mine?sslmode=disable": "postgres://u:p@db:5432/mine?sslmode=disable",
		"host=db user=u": "host=db user=u dbname=simpleops",
	}
	for in, want := range cases {
		if got := withDatabase(in, "simpleops"); got != want {
			t.Errorf("withDatabase(%q) = %q，应该是 %q", in, got, want)
		}
	}
}

// 下面要真的 PostgreSQL：SIMPLEOPS_TEST_DATABASE_URL 指向一个能建库的账号（例如 postgres）。
func testServer(t *testing.T) *url.URL {
	t.Helper()
	raw := os.Getenv("SIMPLEOPS_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("没有设置 SIMPLEOPS_TEST_DATABASE_URL，跳过")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func dropDatabase(t *testing.T, server *url.URL, name string) {
	t.Helper()
	admin := *server
	admin.Path = "/postgres"
	db, err := storage.Open(context.Background(), admin.String(), storage.Options{MaxOpenConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.SQL.Exec(fmt.Sprintf(`DROP DATABASE IF EXISTS %q WITH (FORCE)`, name)); err != nil {
		t.Fatal(err)
	}
}

func TestTestCreatesDatabaseAndSaveRecordsActive(t *testing.T) {
	server := testServer(t)
	name := fmt.Sprintf("simpleops_setup_test_%d", time.Now().UnixNano()%1_000_000)
	dropDatabase(t, server, name)
	t.Cleanup(func() { dropDatabase(t, server, name) })

	dataDir := t.TempDir()
	store, err := dbswitch.NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	restarted := make(chan struct{})
	s := &Service{Product: "simpleops-agent", Name: "SimpleOps Agent", Database: name, Set: storage.AgentSet, Store: store,
		Restart: func() { close(restarted) }}

	// 页面上只填服务地址，不填库名：用程序自己的库名，没有就建。
	in := dbswitch.Input{Host: server.Hostname(), Port: atoi(server.Port()), User: server.User.Username(), SSLMode: "disable"}
	if p, ok := server.User.Password(); ok {
		in.Password = p
	}
	conn, err := s.ConnString(in)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r := s.Test(ctx, conn)
	if !r.OK || !r.Created || r.Contents != ContentsEmpty {
		t.Fatalf("新库应该能用、是这次建的、空的：%+v", r)
	}
	// 再测一次：库已经在了，不算新建。
	if r := s.Test(ctx, conn); !r.OK || r.Created {
		t.Fatalf("第二次测试不该再建库：%+v", r)
	}

	if _, err := s.Save(ctx, conn); err != nil {
		t.Fatal(err)
	}
	select {
	case <-restarted:
	case <-time.After(3 * time.Second):
		t.Fatal("保存后应该重启")
	}
	// 程序重启后照常按 database.json 里的地址启动（安装时没有地址）。
	got, addr, err := dbswitch.ActiveConn(dataDir, func() (string, error) {
		return "", errors.New("不该用安装时的地址")
	})
	if err != nil || got != conn || addr.Install {
		t.Fatalf("保存的地址不对：%v %+v", err, addr)
	}
	if _, err := s.Save(ctx, conn); err == nil {
		t.Fatal("保存过一次后不该再保存")
	}
}

func TestTestRefusesTheOtherProgramsDatabase(t *testing.T) {
	server := testServer(t)
	name := fmt.Sprintf("simpleops_setup_other_%d", time.Now().UnixNano()%1_000_000)
	dropDatabase(t, server, name)
	t.Cleanup(func() { dropDatabase(t, server, name) })

	target := *server
	target.Path = "/" + name
	ctx := context.Background()
	db, err := storage.Open(ctx, target.String(), storage.Options{MaxOpenConns: 1, Database: name})
	if err != nil {
		t.Fatal(err)
	}
	// 知识库平台（另一个程序）的库：有知识库文档表、没有会话表。
	if _, err := db.SQL.Exec(`CREATE TABLE kb_documents (id int); CREATE TABLE schema_migrations (version int)`); err != nil {
		t.Fatal(err)
	}
	agent := &Service{Name: "SimpleOps Agent", Database: "simpleops", Set: storage.AgentSet}
	if r := agent.Test(ctx, target.String()); r.OK || r.Contents != ContentsOther {
		t.Fatalf("Agent 不该接知识库平台的库：%+v", r)
	}

	// Agent 自己的库（有会话表）：已有数据，接着用。
	if _, err := db.SQL.Exec(`DROP TABLE kb_documents; CREATE TABLE conversations (id int)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if r := agent.Test(ctx, target.String()); r.Contents != ContentsOurs {
		t.Fatalf("Agent 应该认出自己的库：%+v", r)
	}
}

func atoi(s string) int {
	n := 0
	fmt.Sscanf(s, "%d", &n)
	return n
}
