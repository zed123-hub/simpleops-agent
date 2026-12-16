package storage_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/storage"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// 用户只填数据库服务的地址和账号：连接串里没写库名就用程序自己的库名，库不存在就建一个；
// 连接串里写了一个不存在的库名也照样建。没设 Database 时保持原样（不建库，报库不存在）。
func TestOpenCreatesOwnDatabase(t *testing.T) {
	base := os.Getenv(storagetest.EnvURL)
	if base == "" {
		t.Skipf("没有设置 %s，跳过需要 PostgreSQL 的测试", storagetest.EnvURL)
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin, err := storage.Open(ctx, base, storage.Options{MaxOpenConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()

	randName := func() string {
		b := make([]byte, 4)
		_, _ = rand.Read(b)
		return "autocreate_" + hex.EncodeToString(b)
	}
	exists := func(name string) bool {
		var n int
		if err := admin.SQL.QueryRowContext(ctx, `SELECT count(*) FROM pg_database WHERE datname = $1`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	drop := func(name string) {
		t.Cleanup(func() { admin.SQL.ExecContext(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`) })
	}

	// 1. 只有地址（没有库名）
	name := randName()
	drop(name)
	noDB := *u
	noDB.Path = ""
	db, err := storage.Open(ctx, noDB.String(), storage.Options{MaxOpenConns: 1, Database: name})
	if err != nil {
		t.Fatalf("只填地址应该自动建库：%v", err)
	}
	if db.Name != name || !exists(name) {
		t.Fatalf("库名应该是 %s，得到 %s（存在：%v）", name, db.Name, exists(name))
	}
	db.Close()
	// 再连一次：库已经有了，直接用
	db, err = storage.Open(ctx, noDB.String(), storage.Options{MaxOpenConns: 1, Database: name})
	if err != nil {
		t.Fatalf("第二次连接失败：%v", err)
	}
	db.Close()

	// 2. 写了一个不存在的库名
	other := randName()
	drop(other)
	withDB := *u
	withDB.Path = "/" + other
	db, err = storage.Open(ctx, withDB.String(), storage.Options{MaxOpenConns: 1, Database: storage.AgentDatabase})
	if err != nil || db.Name != other || !exists(other) {
		t.Fatalf("写了库名就建那个库：err=%v", err)
	}
	db.Close()

	// 3. 不给 Database：不建库，直接报库不存在，而且不会傻等
	missing := randName()
	withDB.Path = "/" + missing
	_, err = storage.Open(ctx, withDB.String(), storage.Options{MaxOpenConns: 1, WaitFor: 60e9})
	if err == nil || !strings.Contains(err.Error(), missing) || exists(missing) {
		t.Fatalf("没给 Database 时应该报库不存在：%v", err)
	}
}
