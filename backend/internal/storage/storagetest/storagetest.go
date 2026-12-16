// Package storagetest 给各模块的测试准备干净的 PostgreSQL 数据库。只在测试里引用，不会编进程序。
//
// 用法：先准备一个装了 pgvector 的 PostgreSQL，再设置环境变量运行测试：
//
//	SIMPLEOPS_TEST_DATABASE_URL='postgres://postgres@127.0.0.1:15432/postgres?sslmode=disable' go test ./...
//
// 每个测试在这个库里新建一个自己的 schema、执行全部迁移脚本，测试结束后整个删掉，
// 测试之间互不影响，也可以并行跑。没设置环境变量时，用到数据库的测试会跳过并说明原因。
package storagetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"strings"
	"testing"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/kbstore"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// EnvURL 是测试数据库连接串的环境变量名。
const EnvURL = "SIMPLEOPS_TEST_DATABASE_URL"

// Open 返回一个已经建好全部表的空数据库。
func Open(t testing.TB) *storage.Database {
	t.Helper()
	return OpenAt(t, 0)
}

// OpenAt 返回只执行到第 version 个迁移脚本的空数据库（0 表示全部），测试新迁移脚本怎么转换旧数据时用。
func OpenAt(t testing.TB, version int) *storage.Database {
	t.Helper()
	return openSet(t, storage.AgentSet, version)
}

// OpenKnowledge 返回一个建好知识库平台全部表的空数据库（知识库平台和 Agent 各用各的库）。
func OpenKnowledge(t testing.TB) *storage.Database {
	t.Helper()
	return openSet(t, kbstore.Migrations, 0)
}

// GormKnowledge 是 OpenKnowledge 的简写。
func GormKnowledge(t testing.TB) *gorm.DB { return OpenKnowledge(t).Gorm }

func openSet(t testing.TB, set storage.Set, version int) *storage.Database {
	t.Helper()
	url := os.Getenv(EnvURL)
	if url == "" {
		t.Skipf("没有设置 %s，跳过需要 PostgreSQL 的测试（见 internal/storage/storagetest 的说明）", EnvURL)
	}
	ctx := context.Background()

	admin, err := storage.Open(ctx, url, storage.Options{MaxOpenConns: 2})
	if err != nil {
		t.Fatalf("连接测试数据库失败: %v", err)
	}
	// pgvector 装在 public 里，所有测试 schema 共用（扩展是整个库唯一的）。
	if _, err := admin.SQL.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS vector SCHEMA public`); err != nil {
		t.Fatalf("测试数据库没有 pgvector: %v", err)
	}
	schema := "t_" + randomHex(6)
	if _, err := admin.SQL.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatalf("新建测试 schema 失败: %v", err)
	}

	db, err := storage.Open(ctx, url, storage.Options{MaxOpenConns: 8, SearchPath: schema + ", public"})
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if _, err := set.MigrateTo(ctx, db, version); err != nil {
		t.Fatalf("执行迁移脚本失败: %v", err)
	}
	t.Cleanup(func() {
		db.Close()
		admin.SQL.ExecContext(context.Background(), `DROP SCHEMA `+schema+` CASCADE`)
		admin.Close()
	})
	return db
}

// Gorm 是 Open 的简写，只要 Gorm 句柄的测试用它。
func Gorm(t testing.TB) *gorm.DB { return Open(t).Gorm }

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// EmptySchemaURL 在测试库里新建一个空 schema，返回只看这个 schema 的连接串（search_path 写在连接串里），
// 测试“换到一个新库”时当作那个新库。测试结束后删掉。
func EmptySchemaURL(t testing.TB) string {
	t.Helper()
	base := os.Getenv(EnvURL)
	if base == "" {
		t.Skipf("没有设置 %s，跳过需要 PostgreSQL 的测试", EnvURL)
	}
	ctx := context.Background()
	admin, err := storage.Open(ctx, base, storage.Options{MaxOpenConns: 1})
	if err != nil {
		t.Fatalf("连接测试数据库失败: %v", err)
	}
	schema := "e_" + randomHex(6)
	if _, err := admin.SQL.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatalf("新建测试 schema 失败: %v", err)
	}
	t.Cleanup(func() {
		admin.SQL.ExecContext(context.Background(), `DROP SCHEMA `+schema+` CASCADE`)
		admin.Close()
	})
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return base + sep + "search_path=" + url.QueryEscape(schema+",public")
}
