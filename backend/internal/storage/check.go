package storage

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// 版本要求（2026-12 核实，依据见 docs/design/12-RAG知识库与数据库设计.md 2.2 节）。
const (
	// MinServerVersion 是最低 PostgreSQL 版本（server_version_num）。14 已于 2026-11 停止维护。
	MinServerVersion = 150000
	// MinVectorVersion 是最低 pgvector 版本：0.5.0 起有 HNSW，0.6.0 是 Ubuntu 24.04 自带的版本。
	MinVectorVersion = "0.6.0"
	// SafeVectorVersion 修复了 CVE-2026-3172（并行建 HNSW 索引时缓冲区溢出）。
	SafeVectorVersion = "0.8.2"
	// IterativeScanVersion 起支持迭代索引扫描，带过滤条件的向量检索能取够数量。
	IterativeScanVersion = "0.8.0"
)

// 自检结果的级别。
const (
	LevelFail = "fail" // 不满足就拒绝启动
	LevelWarn = "warn" // 能用，但建议处理
)

// Problem 是自检发现的一个问题，Message 是给人看的大白话（包括怎么改）。
type Problem struct {
	Level   string `json:"level"`
	Message string `json:"message"`
}

// Report 是一次自检的结果，“设定 › 数据库”和 simpleops-check db 都用它。
type Report struct {
	Target        string        `json:"target"`         // 主机:端口/库名（不含密码）
	Latency       time.Duration `json:"-"`              // 一次查询往返的耗时
	Server        string        `json:"server"`         // 例如 PostgreSQL 18.7
	ServerNum     int           `json:"server_num"`     // 例如 180007
	Encoding      string        `json:"encoding"`       // 应该是 UTF8
	TimeZone      string        `json:"timezone"`       // 会话时区，应该是 UTC
	ClockSkew     time.Duration `json:"-"`              // 数据库时钟 - 本机时钟
	User          string        `json:"user"`           // 连接用的账号
	Schema        string        `json:"schema"`         // 当前 schema
	CanCreate     bool          `json:"can_create"`     // 能不能在当前 schema 里建表
	VectorVersion string        `json:"vector_version"` // 已安装的 pgvector 版本，空表示没装
	VectorOnDisk  string        `json:"vector_on_disk"` // 数据库服务器上可安装的 pgvector 版本
	Problems      []Problem     `json:"problems"`
}

// Failed 表示有不满足、必须先处理的问题。
func (r *Report) Failed() bool {
	for _, p := range r.Problems {
		if p.Level == LevelFail {
			return true
		}
	}
	return false
}

// FailureText 把所有“不满足”的问题拼成一段话，用作拒绝启动的原因。
func (r *Report) FailureText() string {
	var lines []string
	for _, p := range r.Problems {
		if p.Level == LevelFail {
			lines = append(lines, p.Message)
		}
	}
	return strings.Join(lines, "\n")
}

// Features 是按 pgvector 版本决定的检索行为，给知识库模块用。
type Features struct {
	// IterativeScan 为 true 时，向量检索打开迭代索引扫描（pgvector ≥ 0.8.0）。
	IterativeScan bool
	// AvoidParallelBuild 为 true 时，建 HNSW 索引前关掉并行建索引，避开 CVE-2026-3172（pgvector < 0.8.2）。
	AvoidParallelBuild bool
}

// Features 根据已安装的 pgvector 版本返回检索行为。
func (r *Report) Features() Features {
	return Features{
		IterativeScan:      VersionAtLeast(r.VectorVersion, IterativeScanVersion),
		AvoidParallelBuild: !VersionAtLeast(r.VectorVersion, SafeVectorVersion),
	}
}

func (r *Report) fail(format string, args ...any) {
	r.Problems = append(r.Problems, Problem{Level: LevelFail, Message: fmt.Sprintf(format, args...)})
}

func (r *Report) warn(format string, args ...any) {
	r.Problems = append(r.Problems, Problem{Level: LevelWarn, Message: fmt.Sprintf(format, args...)})
}

// EnsureVector 在没装 pgvector 时尝试安装（需要相应权限）。
// 装不上不报错：Check 会说明原因和请 DBA 执行的语句。
func EnsureVector(ctx context.Context, d *Database) {
	var installed int
	d.SQL.QueryRowContext(ctx, `SELECT count(*) FROM pg_extension WHERE extname = 'vector'`).Scan(&installed)
	if installed == 0 {
		d.SQL.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS vector`)
	}
}

// Check 检查数据库是否满足 Agent 的要求（Agent 不需要 pgvector）。查询本身出错（例如连接断开）时也记成“不满足”。
func Check(ctx context.Context, d *Database) *Report {
	return check(ctx, d, false, false)
}

// CheckVector 检查数据库是否满足知识库平台的要求：比 Check 多要 pgvector。
func CheckVector(ctx context.Context, d *Database) *Report {
	return check(ctx, d, false, true)
}

// CheckCandidate 是还没连上服务的库的检查（更换数据库地址前的测试、simpleops-check db）：和 Check 一样，只是不改动那个库。
func CheckCandidate(ctx context.Context, d *Database) *Report {
	return check(ctx, d, true, false)
}

// CheckCandidateVector 是知识库平台的 CheckCandidate：没启用 pgvector 时，在一个随即回滚的事务里试着启用，
// 能启用就只提醒“启动时会自动启用”，不算不满足。
func CheckCandidateVector(ctx context.Context, d *Database) *Report {
	return check(ctx, d, true, true)
}

// vectorCreatable 在事务里试一下 CREATE EXTENSION vector 再回滚，看这个账号能不能启用 pgvector。
func vectorCreatable(ctx context.Context, d *Database) bool {
	tx, err := d.SQL.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS vector`)
	return err == nil
}

func check(ctx context.Context, d *Database, candidate, needVector bool) *Report {
	r := &Report{Target: d.Target}

	start := time.Now()
	var dbNow time.Time
	err := d.SQL.QueryRowContext(ctx, `
		SELECT current_setting('server_version'), current_setting('server_version_num')::int,
		       current_setting('server_encoding'), current_setting('TimeZone'),
		       current_user, current_schema(), now(),
		       has_schema_privilege(current_schema(), 'CREATE')`).
		Scan(&r.Server, &r.ServerNum, &r.Encoding, &r.TimeZone, &r.User, &r.Schema, &dbNow, &r.CanCreate)
	r.Latency = time.Since(start)
	if err != nil {
		r.fail("查询数据库基本信息失败：%s", plainError(err))
		return r
	}
	r.ClockSkew = dbNow.Sub(start.Add(r.Latency / 2)).Round(time.Second)
	r.Server = "PostgreSQL " + strings.Fields(r.Server)[0]

	if r.ServerNum < MinServerVersion {
		r.fail("数据库是 %s，太旧了。最低要求 PostgreSQL 15，推荐 17 或 18。", r.Server)
	}
	if r.Encoding != "UTF8" {
		r.fail("数据库字符集是 %s，中文会变乱码。请用 ENCODING 'UTF8' 重新建库（CREATE DATABASE … ENCODING 'UTF8' TEMPLATE template0）。", r.Encoding)
	}
	if r.TimeZone != "UTC" {
		r.warn("会话时区是 %s，不是 UTC：时间仍然按绝对时间存储，但请确认连接串里没有覆盖 timezone 参数。", r.TimeZone)
	}
	if abs(r.ClockSkew) > time.Minute {
		r.warn("数据库服务器和本机的时钟相差 %s，“最近一小时”这类问题可能算错时间段。请两边都开启时间同步（chrony/ntp）。", r.ClockSkew)
	}

	d.SQL.QueryRowContext(ctx, `SELECT coalesce((SELECT extversion FROM pg_extension WHERE extname = 'vector'), '')`).Scan(&r.VectorVersion)
	d.SQL.QueryRowContext(ctx, `SELECT coalesce((SELECT default_version FROM pg_available_extensions WHERE name = 'vector'), '')`).Scan(&r.VectorOnDisk)
	if !needVector {
		return r // 只有知识库平台用 pgvector
	}
	switch {
	case r.VectorVersion == "" && r.VectorOnDisk == "":
		r.fail("数据库服务器上没有安装 pgvector 扩展。请在数据库服务器上安装 pgvector（%s 或更高，推荐 %s 以上），再在库里执行：CREATE EXTENSION vector;",
			MinVectorVersion, SafeVectorVersion)
	case r.VectorVersion == "" && candidate && vectorCreatable(ctx, d):
		r.warn("这个库还没启用 pgvector 扩展，知识库平台启动时会自动启用（CREATE EXTENSION vector）。")
	case r.VectorVersion == "":
		r.fail("数据库没有启用 pgvector 扩展，账号 %s 也没有权限启用。请 DBA 在这个库里执行：CREATE EXTENSION vector;", r.User)
	case !VersionAtLeast(r.VectorVersion, MinVectorVersion):
		r.fail("pgvector 是 %s，太旧了。最低 %s，推荐 %s 以上（升级后执行 ALTER EXTENSION vector UPDATE;）。",
			r.VectorVersion, MinVectorVersion, SafeVectorVersion)
	case !VersionAtLeast(r.VectorVersion, SafeVectorVersion):
		r.warn("pgvector 是 %s，低于 %s，有安全漏洞 CVE-2026-3172（并行建索引时缓冲区溢出）。知识库平台建索引时会自动关掉并行建索引避开它，仍建议升级。",
			r.VectorVersion, SafeVectorVersion)
	}
	return r
}

// CheckSchema 检查 Agent 的表结构：没建完时需要建表权限；数据库里的版本比程序新时拒绝启动。
func CheckSchema(ctx context.Context, d *Database, r *Report) { CheckSchemaSet(ctx, d, r, AgentSet) }

// CheckSchemaSet 按指定的一套迁移脚本检查表结构。
func CheckSchemaSet(ctx context.Context, d *Database, r *Report, set Set) {
	status, err := set.Status(ctx, d)
	if err != nil {
		r.fail("读取表结构版本失败：%s", plainError(err))
		return
	}
	if status.Current > status.Latest {
		r.fail("数据库里的表结构版本（%d）比程序认识的（%d）新：多半是装了新版又退回了旧版。请升级程序，或用升级前的备份恢复。",
			status.Current, status.Latest)
	}
	if len(status.Pending) > 0 && !r.CanCreate {
		r.fail("账号 %s 在 schema %s 里没有建表权限，表结构建不了。请执行：GRANT CREATE, USAGE ON SCHEMA %s TO %s;",
			r.User, r.Schema, r.Schema, r.User)
	}
	for _, m := range status.Changed {
		r.fail("迁移脚本 %04d_%s 在执行之后被改过（校验和对不上）。已发布的脚本不能修改，表结构变更请加新脚本。", m.Version, m.Name)
	}
}

// VersionAtLeast 比较 "0.8.2" 这样的版本号：v ≥ min 时返回 true。v 为空返回 false。
func VersionAtLeast(v, min string) bool {
	if v == "" {
		return false
	}
	a, b := strings.Split(v, "."), strings.Split(min, ".")
	for i := 0; i < len(a) || i < len(b); i++ {
		x, y := part(a, i), part(b, i)
		if x != y {
			return x > y
		}
	}
	return true
}

func part(parts []string, i int) int {
	if i >= len(parts) {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimLeftFunc(parts[i], func(r rune) bool { return r < '0' || r > '9' }))
	return n
}

func abs(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}
