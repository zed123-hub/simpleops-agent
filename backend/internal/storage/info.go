package storage

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// “设定 › 数据库”页面和 simpleops-check db 显示的信息（见 docs/design/12 2.10 节）。
// 只读：页面上不提供恢复按钮，恢复要在服务器上执行 restore-db.sh（会覆盖数据，需要人确认）。

// BackupStatus 是内置数据库最近一次备份的情况（由 backup-db.sh 写 last-backup.json）。
type BackupStatus struct {
	At      time.Time `json:"at"`
	File    string    `json:"file"`
	Bytes   int64     `json:"bytes"`
	OK      bool      `json:"ok"`
	Message string    `json:"message"`
	Kept    int       `json:"kept"` // 目录里现在留着几份备份
}

// BackupFile 是备份目录里的一份备份。
type BackupFile struct {
	Name  string    `json:"name"`
	Bytes int64     `json:"bytes"`
	At    time.Time `json:"at"`
}

// Info 是数据库的整体情况。
type Info struct {
	Mode       string        `json:"mode"` // builtin（安装时内置）/ external（客户已有的数据库）
	Report     *Report       `json:"report"`
	LatencyMS  int64         `json:"latency_ms"`
	Migrations *Status       `json:"migrations"`
	SizeBytes  int64         `json:"size_bytes"`
	Pool       PoolStats     `json:"pool"`
	Backup     *BackupStatus `json:"backup"`     // 只有内置数据库有，没备份过时为空
	Backups    []BackupFile  `json:"backups"`    // 备份目录里的备份，新的在前
	BackupDir  string        `json:"backup_dir"` // 备份放在哪里
	CheckedAt  time.Time     `json:"checked_at"`
}

// PoolStats 是连接池的使用情况。
type PoolStats struct {
	MaxOpen int `json:"max_open"`
	Open    int `json:"open"`
	InUse   int `json:"in_use"`
	Idle    int `json:"idle"`
}

// Inspector 收集数据库信息。
type Inspector struct {
	DB        *Database
	Mode      string
	BackupDir string
	// Candidate 为 true 时用 CheckCandidate（simpleops-check db：服务可能还没启动过，pgvector 能自动启用就不算失败）。
	Candidate bool
	// Set 是这个数据库用的建表脚本（为空是 Agent 的）；知识库平台传 kbstore.Migrations，同时要求 pgvector。
	Set *Set
}

// Info 做一次自检并收集信息。
func (i *Inspector) Info(ctx context.Context) (any, error) {
	set, needVector := AgentSet, false
	if i.Set != nil {
		set, needVector = *i.Set, true
	}
	r := check(ctx, i.DB, i.Candidate, needVector)
	CheckSchemaSet(ctx, i.DB, r, set)
	info := &Info{Mode: i.Mode, Report: r, LatencyMS: r.Latency.Milliseconds(), BackupDir: i.BackupDir, CheckedAt: time.Now().UTC()}
	if status, err := set.Status(ctx, i.DB); err == nil {
		info.Migrations = status
	}
	i.DB.SQL.QueryRowContext(ctx, `SELECT pg_database_size(current_database())`).Scan(&info.SizeBytes)
	stats := i.DB.SQL.Stats()
	info.Pool = PoolStats{MaxOpen: stats.MaxOpenConnections, Open: stats.OpenConnections, InUse: stats.InUse, Idle: stats.Idle}
	if i.BackupDir != "" {
		info.Backup = readBackupStatus(i.BackupDir)
		info.Backups = listBackups(i.BackupDir)
	}
	return info, nil
}

// readBackupStatus 读备份目录里的 last-backup.json，并数一下留着几份备份。
func readBackupStatus(dir string) *BackupStatus {
	raw, err := os.ReadFile(filepath.Join(dir, "last-backup.json"))
	if err != nil {
		return nil
	}
	var s BackupStatus
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	files, _ := filepath.Glob(filepath.Join(dir, "simpleops-*.dump"))
	s.Kept = len(files)
	return &s
}

// listBackups 列出备份目录里的 simpleops-*.dump，新的在前（文件名里是时间，倒序排就是从新到旧）。
func listBackups(dir string) []BackupFile {
	files, _ := filepath.Glob(filepath.Join(dir, "simpleops-*.dump"))
	sort.Sort(sort.Reverse(sort.StringSlice(files)))
	out := []BackupFile{}
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil {
			continue
		}
		out = append(out, BackupFile{Name: filepath.Base(f), Bytes: st.Size(), At: st.ModTime().UTC()})
	}
	return out
}
