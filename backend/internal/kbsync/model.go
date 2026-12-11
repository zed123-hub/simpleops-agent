// Package kbsync 是知识库的更新策略：把 Git 仓库里的设计书、参数表等生产资料单向同步进知识库
// （docs/design/26-知识库更新策略.md）。
//
// 做法：
//   - 知识库的一个文件夹绑定仓库的一个目录（Source）；文件夹结构和仓库一致；
//   - 定时（默认每天 03:00，按环境时区）或手动“立即同步”时，用纯 Go 的 git 库浅克隆最新一次提交，
//     不用装 git，也不调用大模型；
//   - 按 Git 的文件内容哈希（blob）比对上次同步的结果（File）：没变的跳过，新增的建文档，改过的存成新版本，
//     仓库里删掉的文档移进回收站；
//   - 每次同步记一条运行记录（Run）：新增、更新、移进回收站、没变、跳过、失败各几个，有变化或出问题的文件逐个列出；
//   - 失败时按来源的通知设置发通知（默认只在失败时发，走环境的“任务结果”通知规则）。
//
// 同步来的文档只读（原件只在 Git 上改）：页面上不能上传、改正文、移动或删除，限制在 httpapi 按
// rag.Service.SyncedFolder / SyncedDocument 判断。50MB 上限、敏感信息打码、建索引都沿用知识库原来的规则。
package kbsync

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/task"
)

// 错误。
var (
	ErrInvalid  = errors.New("Git 来源设置有误")
	ErrNotFound = errors.New("Git 来源不存在")
	ErrBusy     = errors.New("这个来源正在同步，等这次同步完再操作")
	ErrRunGone  = errors.New("同步记录不存在")
)

// 通知方式。
const (
	NotifyFailure = "failure" // 只在失败（或有文件失败）时通知（默认）
	NotifyAlways  = "always"  // 每次同步完都通知
	NotifyNone    = "none"    // 不通知
)

// 生成“在 Git 中打开”链接的平台。
const (
	PlatformAuto   = ""       // 按地址猜：github.com → GitHub，含 gitea / codeberg / forgejo → Gitea，其余按 GitLab
	PlatformGitHub = "github" // {仓库}/blob/{提交}/{路径}
	PlatformGitLab = "gitlab" // {仓库}/-/blob/{提交}/{路径}
	PlatformGitea  = "gitea"  // {仓库}/src/commit/{提交}/{路径}（Gitea、Forgejo、Codeberg）
	PlatformNone   = "none"   // 不生成链接
)

// 运行记录的触发方式和状态。
const (
	TriggerSchedule = "schedule" // 定时
	TriggerCatchup  = "catchup"  // 补跑（服务停机错过了定时）
	TriggerManual   = "manual"   // 手动“立即同步”（新绑定后的第一次也算手动）

	RunQueued  = "queued"
	RunRunning = "running"
	RunDone    = "done"    // 全部成功
	RunPartial = "partial" // 同步完了，但有文件失败
	RunFailed  = "failed"  // 没同步成（连不上、认证失败、分支或目录不存在……）
)

// 每个文件的处理结果（Item.Action）。
const (
	ActionCreated = "created" // 新建文档
	ActionUpdated = "updated" // 存成新版本
	ActionDeleted = "deleted" // 仓库里删了，文档移进回收站
	ActionSkipped = "skipped" // 不支持或超过 50MB，没导入
	ActionFailed  = "failed"  // 导入出错，下次同步重试
)

// EveryManual 表示只手动同步，不定时。
const EveryManual = "manual"

// Schedule 是同步时间：每天、每周几（复用任务的规则），或只手动。
type Schedule struct {
	Every    string `json:"every"`              // day / week / manual
	Time     string `json:"time,omitempty"`     // "03:00"
	Weekdays []int  `json:"weekdays,omitempty"` // every=week：1=周一 … 7=周日
}

// DefaultSchedule 是新绑定时默认的同步时间：每天 03:00（环境时区）。
func DefaultSchedule() Schedule { return Schedule{Every: task.EveryDay, Time: "03:00"} }

// Manual 判断是不是只手动同步。
func (s Schedule) Manual() bool { return s.Every == EveryManual }

func (s Schedule) task() task.Schedule {
	return task.Schedule{Every: s.Every, Time: s.Time, Weekdays: s.Weekdays}
}

// Validate 检查同步时间（只收每天、每周、手动三种）。
func (s *Schedule) Validate() error {
	switch s.Every {
	case EveryManual:
		s.Time, s.Weekdays = "", nil
		return nil
	case task.EveryDay, task.EveryWeek:
		ts := s.task()
		if err := ts.Validate(); err != nil {
			return fmt.Errorf("%w：%v", ErrInvalid, err)
		}
		s.Weekdays = ts.Weekdays
		if s.Every == task.EveryDay {
			s.Weekdays = nil
		}
		return nil
	case "":
		*s = DefaultSchedule()
		return nil
	}
	return fmt.Errorf("%w：同步时间只能是每天、每周或只手动", ErrInvalid)
}

// Next 返回下一次定时同步的时间；只手动时返回 nil。
func (s Schedule) Next(after time.Time, loc *time.Location) *time.Time {
	if s.Manual() {
		return nil
	}
	next := s.task().Next(after, loc)
	if next.IsZero() {
		return nil
	}
	return &next
}

// Describe 把同步时间写成人话（通知、操作日志用）。
func (s Schedule) Describe() string {
	if s.Manual() {
		return "只手动同步"
	}
	return s.task().Describe()
}

// Source 是一个 Git 来源：知识库的一个文件夹绑定仓库的一个目录。
type Source struct {
	ID                uint       `gorm:"primaryKey" json:"id"`
	ProjectID         string     `json:"project_id"`
	Environment       string     `json:"environment"` // 文件夹所在的库：环境 ID，空是项目通用库
	FolderID          uint       `json:"folder_id"`
	Name              string     `json:"name"`
	RepoURL           string     `json:"repo_url"`
	Branch            string     `json:"branch"`
	Path              string     `json:"path"` // 仓库里的目录，空是整个仓库
	Platform          string     `json:"platform"`
	IncludeCode       bool       `json:"include_code"`
	Username          string     `json:"username"`
	CredentialRef     string     `json:"credential_ref"`
	Schedule          Schedule   `gorm:"serializer:json" json:"schedule"`
	NotifyMode        string     `json:"notify_mode"`
	NotifyEnvironment string     `json:"notify_environment"`
	Enabled           bool       `json:"enabled"`
	NextRunAt         *time.Time `json:"next_run_at"`
	LastCommit        string     `json:"last_commit"`
	LastSyncedAt      *time.Time `json:"last_synced_at"`
	LastStatus        string     `json:"last_status"`
	LastError         string     `json:"last_error"`
	CreatedBy         string     `json:"created_by"`
	UpdatedBy         string     `json:"updated_by"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`

	// 下面几项不存库，列表和详情里填。
	FolderName string `gorm:"-" json:"folder_name,omitempty"`
	Running    *Run   `gorm:"-" json:"running,omitempty"` // 正在排队或同步的那一次
	Documents  int64  `gorm:"-" json:"documents"`         // 同步进来的文档篇数
}

// TableName 对应迁移 0020_kb_git_sync.sql。
func (Source) TableName() string { return "kb_git_sources" }

// Library 返回文件夹所在的库的说法，例如“环境库 prod”“项目通用库”。
func (s Source) libraryText() string {
	if s.Environment == "" {
		return "项目通用库"
	}
	return "环境库 " + s.Environment
}

// File 是同步过的一个文件：仓库路径 → 内容哈希和对应的知识库文档。
type File struct {
	SourceID   uint   `gorm:"primaryKey"`
	Path       string `gorm:"primaryKey"` // 相对于绑定目录
	BlobSHA    string
	DocumentID *uint
	SkipReason string
	CommitSHA  string
	SyncedAt   time.Time
}

// TableName 对应迁移 0020_kb_git_sync.sql。
func (File) TableName() string { return "kb_git_files" }

// Item 是一次同步里有变化或出问题的一个文件。
type Item struct {
	Path       string `json:"path"`
	Action     string `json:"action"`
	DocumentID uint   `json:"document_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// maxItems 是一条运行记录最多列出的文件数（第一次同步大仓库时几千个文件全列出来没意义）。
const maxItems = 200

// Run 是一次同步。
type Run struct {
	ID             uint       `gorm:"primaryKey" json:"id"`
	SourceID       uint       `json:"source_id"`
	Trigger        string     `json:"trigger"`
	TriggeredBy    string     `json:"triggered_by"`
	Status         string     `json:"status"`
	CommitSHA      string     `json:"commit_sha"`
	CreatedCount   int        `json:"created_count"`
	UpdatedCount   int        `json:"updated_count"`
	DeletedCount   int        `json:"deleted_count"`
	UnchangedCount int        `json:"unchanged_count"`
	SkippedCount   int        `json:"skipped_count"`
	FailedCount    int        `json:"failed_count"`
	IgnoredCount   int        `json:"ignored_count"`
	Items          []Item     `gorm:"serializer:json" json:"items"`
	Error          string     `json:"error"`
	NotifyResult   string     `json:"notify_result"`
	CreatedAt      time.Time  `json:"created_at"`
	StartedAt      *time.Time `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at"`
}

// TableName 对应迁移 0020_kb_git_sync.sql。
func (Run) TableName() string { return "kb_sync_runs" }

// addItem 记一个文件的结果（超过上限只计数）。
func (r *Run) addItem(it Item) {
	if len(r.Items) < maxItems {
		r.Items = append(r.Items, it)
	}
}

// Summary 是这次同步的一句话总结，例如“新增 2，更新 1，移进回收站 1，没变 30”。
func (r Run) Summary() string {
	parts := []string{}
	add := func(label string, n int) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", label, n))
		}
	}
	add("新增", r.CreatedCount)
	add("更新", r.UpdatedCount)
	add("移进回收站", r.DeletedCount)
	add("没变", r.UnchangedCount)
	add("跳过", r.SkippedCount)
	add("失败", r.FailedCount)
	add("不收", r.IgnoredCount)
	if len(parts) == 0 {
		return "没有要同步的文件"
	}
	return strings.Join(parts, "，")
}
