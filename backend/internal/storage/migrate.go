package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log"
	"regexp"
	"sort"
	"strconv"
	"time"
)

// 表结构迁移：migrations/ 目录里每个 SQL 文件是一个版本，文件名形如 0003_knowledge.sql。
//
// 规则（见 docs/design/12 2.5 节）：
//   - 表 schema_migrations 记下执行过的版本号、文件名和内容校验和；
//   - 启动时按版本号顺序执行没跑过的脚本，每个脚本一个事务，要么整个成功，要么整个回滚；
//   - 执行期间持有 PostgreSQL 咨询锁，多个实例同时启动也只有一个在迁移；
//   - 已经执行过的脚本不许再改（校验和对不上时拒绝启动），表结构变更一律加新脚本。

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Set 是一套迁移脚本。Agent 和知识库平台各有一套，各自管自己的数据库，互不相干。
type Set struct {
	Name string // 程序名，用在咨询锁的名字里
	FS   fs.FS  // 脚本所在的文件系统（一般是 embed.FS）
	Dir  string // 脚本所在的目录
}

// AgentSet 是 Agent 自己的迁移脚本（本目录的 migrations/）。
var AgentSet = Set{Name: "simpleops-agent", FS: migrationFiles, Dir: "migrations"}

// Migration 是一个迁移脚本。
type Migration struct {
	Version  int    `json:"version"`
	Name     string `json:"name"`
	SQL      string `json:"-"` // 页面上只显示版本号和文件名
	Checksum string `json:"-"`
}

var migrationName = regexp.MustCompile(`^(\d{4})_([a-z0-9_]+)\.sql$`)

// Migrations 返回 Agent 自带的全部迁移脚本，按版本号排好序。
func Migrations() ([]Migration, error) { return AgentSet.Migrations() }

// Migrations 返回这套脚本，按版本号排好序。
func (set Set) Migrations() ([]Migration, error) {
	entries, err := fs.ReadDir(set.FS, set.Dir)
	if err != nil {
		return nil, err
	}
	var list []Migration
	for _, e := range entries {
		m := migrationName.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("迁移脚本文件名不对：%s（应该形如 0003_knowledge.sql）", e.Name())
		}
		body, err := fs.ReadFile(set.FS, set.Dir+"/"+e.Name())
		if err != nil {
			return nil, err
		}
		version, _ := strconv.Atoi(m[1])
		sum := sha256.Sum256(body)
		list = append(list, Migration{Version: version, Name: m[2], SQL: string(body), Checksum: hex.EncodeToString(sum[:])})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Version < list[j].Version })
	for i := range list {
		if list[i].Version != i+1 {
			return nil, fmt.Errorf("迁移脚本版本号不连续：缺少 %04d", i+1)
		}
	}
	return list, nil
}

var createTable = regexp.MustCompile(`(?i)CREATE TABLE (?:IF NOT EXISTS )?([a-z_][a-z0-9_]*)`)

// TableNames 返回 Agent 的迁移脚本会建的全部表名（更换数据库地址前检查新库里有没有同名的别的表）。
func TableNames() ([]string, error) { return AgentSet.TableNames() }

// TableNames 返回这套迁移脚本会建的全部表名。
func (set Set) TableNames() ([]string, error) {
	all, err := set.Migrations()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, m := range all {
		for _, sub := range createTable.FindAllStringSubmatch(m.SQL, -1) {
			names = append(names, sub[1])
		}
	}
	return append(names, "schema_migrations"), nil
}

// Status 是表结构的版本情况。
type Status struct {
	Current int         `json:"current"` // 数据库里执行到第几个
	Latest  int         `json:"latest"`  // 程序认识到第几个
	Pending []Migration `json:"pending"` // 还没执行的
	Changed []Migration `json:"changed"` // 执行过、但内容被改过的（校验和对不上）
}

// MigrationStatus 读取 Agent 的表结构版本情况，不做任何修改。
func MigrationStatus(ctx context.Context, d *Database) (*Status, error) {
	return AgentSet.Status(ctx, d)
}

// Status 读取这套脚本在数据库里的版本情况，不做任何修改。
func (set Set) Status(ctx context.Context, d *Database) (*Status, error) {
	all, err := set.Migrations()
	if err != nil {
		return nil, err
	}
	applied, err := appliedMigrations(ctx, d.SQL)
	if err != nil {
		return nil, err
	}
	status := &Status{Latest: len(all)}
	for v := range applied {
		status.Current = max(status.Current, v)
	}
	for _, m := range all {
		sum, done := applied[m.Version]
		switch {
		case !done:
			status.Pending = append(status.Pending, m)
		case sum != m.Checksum:
			status.Changed = append(status.Changed, m)
		}
	}
	return status, nil
}

// appliedMigrations 返回已执行的版本号 → 校验和。表还不存在时返回空。
func appliedMigrations(ctx context.Context, db *sql.DB) (map[int]string, error) {
	applied := map[int]string{}
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return applied, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v int
		var sum string
		if err := rows.Scan(&v, &sum); err != nil {
			return nil, err
		}
		applied[v] = sum
	}
	return applied, rows.Err()
}

// Migrate 执行 Agent 没跑过的迁移脚本，返回这次执行了哪些。
func Migrate(ctx context.Context, d *Database) ([]Migration, error) {
	return AgentSet.MigrateTo(ctx, d, 0)
}

// MigrateTo 只执行 Agent 的前 upTo 个脚本（0 表示全部）。测试迁移脚本时用：先迁到旧版本、写入旧格式的数据，再执行新脚本。
func MigrateTo(ctx context.Context, d *Database, upTo int) ([]Migration, error) {
	return AgentSet.MigrateTo(ctx, d, upTo)
}

// Migrate 执行这套脚本里没跑过的，返回这次执行了哪些。
func (set Set) Migrate(ctx context.Context, d *Database) ([]Migration, error) {
	return set.MigrateTo(ctx, d, 0)
}

// MigrateTo 只执行这套脚本的前 upTo 个（0 表示全部）。
func (set Set) MigrateTo(ctx context.Context, d *Database, upTo int) ([]Migration, error) {
	all, err := set.Migrations()
	if err != nil {
		return nil, err
	}
	if upTo > 0 && upTo < len(all) {
		all = all[:upTo]
	}

	// 咨询锁要在同一个连接上加和解，所以单独借一个连接。
	conn, err := d.SQL.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	// 锁的编号按 schema 区分：测试时每个测试用自己的 schema，互不等待。
	// 迁移集合的名字用参数传，不拼进 SQL 文本。
	const (
		lockSQL   = `SELECT pg_advisory_lock(hashtext($1::text || ':migrate:' || current_schema()))`
		unlockSQL = `SELECT pg_advisory_unlock(hashtext($1::text || ':migrate:' || current_schema()))`
	)
	lockCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if _, err := conn.ExecContext(lockCtx, lockSQL, set.Name); err != nil {
		return nil, fmt.Errorf("等待迁移锁超时（可能有另一个 Agent 实例正在迁移）: %w", err)
	}
	defer func() {
		// conn.Close 只是把连接还给连接池，会话还在：解锁失败的话锁会一直占着，至少要留下记录。
		if _, err := conn.ExecContext(context.Background(), unlockSQL, set.Name); err != nil {
			log.Printf("警告：迁移锁（%s）没解开：%v", set.Name, err)
		}
	}()

	if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    int PRIMARY KEY,
		name       text NOT NULL,
		checksum   text NOT NULL,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return nil, fmt.Errorf("建迁移记录表失败: %w", err)
	}

	// 已执行过的脚本一定要读全：漏读一条，下面就会把它当成没执行过再执行一遍。
	applied, err := readApplied(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("读取迁移记录失败: %w", err)
	}

	var done []Migration
	for _, m := range all {
		if sum, ok := applied[m.Version]; ok {
			if sum != m.Checksum {
				return done, fmt.Errorf("迁移脚本 %04d_%s 在执行之后被改过（校验和对不上），拒绝继续", m.Version, m.Name)
			}
			continue
		}
		if err := applyOne(ctx, conn, m); err != nil {
			return done, err
		}
		done = append(done, m)
	}
	return done, nil
}

// readApplied 读出已执行过的脚本：版本号 → 当时的校验和。
func readApplied(ctx context.Context, conn *sql.Conn) (map[int]string, error) {
	rows, err := conn.QueryContext(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	applied := map[int]string{}
	for rows.Next() {
		var v int
		var sum string
		if err := rows.Scan(&v, &sum); err != nil {
			return nil, err
		}
		applied[v] = sum
	}
	return applied, rows.Err()
}

// applyOne 在一个事务里执行一个脚本并记录下来。
// 脚本里可以有多条语句：没有参数的 Exec 走 PostgreSQL 的简单协议，支持一次发多条。
func applyOne(ctx context.Context, conn *sql.Conn, m Migration) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // 提交成功后再回滚是空操作
	if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
		return fmt.Errorf("执行迁移脚本 %04d_%s 失败: %s", m.Version, m.Name, plainError(err))
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, name, checksum) VALUES ($1, $2, $3)`,
		m.Version, m.Name, m.Checksum); err != nil {
		return err
	}
	return tx.Commit()
}
