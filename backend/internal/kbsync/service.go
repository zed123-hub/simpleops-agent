package kbsync

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path"
	"regexp"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
	"github.com/zed123-hub/simpleops-agent/internal/secretref"
)

// JobKind 是同步任务在任务队列里的种类。
const JobKind = "kb.git_sync"

// Notifier 是发通知的接口（notify.Service 实现）。
type Notifier interface {
	Dispatch(ctx context.Context, projectID, environment string, m notify.Message) []notify.Delivery
}

// Config 是同步的设置。
type Config struct {
	WorkDir   string        // 浅克隆用的临时目录（数据目录下的 tmp/kbsync），同步完就删
	PublicURL string        // SimpleOps 的网页地址（通知里的“打开知识库”链接），可以为空
	Tick      time.Duration // 多久看一次有没有到点的来源（默认 1 分钟）
	Timeout   time.Duration // 一次同步最长多久（默认 20 分钟，要比任务队列的租约 30 分钟短）
}

// Service 管 Git 来源和同步。
type Service struct {
	db       *gorm.DB
	kb       *rag.Service
	inv      *inventory.Inventory
	notifier Notifier
	queue    jobs.Queue
	worker   *jobs.Worker
	cfg      Config
	now      func() time.Time
}

// NewService 创建服务。queue 为空时不能同步（只用于测试）。
func NewService(db *gorm.DB, kb *rag.Service, inv *inventory.Inventory, notifier Notifier, queue jobs.Queue, cfg Config) *Service {
	if cfg.Tick <= 0 {
		cfg.Tick = time.Minute
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 20 * time.Minute
	}
	s := &Service{db: db, kb: kb, inv: inv, notifier: notifier, queue: queue, cfg: cfg, now: time.Now}
	if queue != nil {
		s.worker = &jobs.Worker{Name: "知识库同步", Queue: queue, Handlers: map[string]jobs.Handler{JobKind: s.handleJob}}
	}
	return s
}

// staleAfter：正在同步的记录超过这么久还没结束，认为执行它的服务已经停了（不再挡着下一次同步）。
func (s *Service) staleAfter() time.Duration { return s.cfg.Timeout + 10*time.Minute }

// ---- 来源的增删改查 ----

// Input 是新建或修改来源时填的内容。
type Input struct {
	Name              string   `json:"name"`
	FolderID          *uint    `json:"folder_id"`  // 绑定已有的空文件夹
	NewFolder         string   `json:"new_folder"` // 或者在库的根目录新建一个文件夹来绑定
	RepoURL           string   `json:"repo_url"`
	Branch            string   `json:"branch"`
	Path              string   `json:"path"`
	Platform          string   `json:"platform"`
	IncludeCode       bool     `json:"include_code"`
	Username          string   `json:"username"`
	CredentialRef     string   `json:"credential_ref"`
	Schedule          Schedule `json:"schedule"`
	NotifyMode        string   `json:"notify_mode"`
	NotifyEnvironment string   `json:"notify_environment"`
	Enabled           *bool    `json:"enabled"`
}

// branchPattern 是分支名允许的字符（git check-ref-format 的常见子集）。
var branchPattern = regexp.MustCompile(`^[A-Za-z0-9._/\-]+$`)

// fill 检查并填好来源的设置（folder 之外的部分）。
func (s *Service) fill(src *Source, in Input) error {
	repo, err := CheckRepoURL(in.RepoURL)
	if err != nil {
		return err
	}
	branch := strings.TrimSpace(in.Branch)
	if branch == "" {
		branch = "main"
	}
	if !branchPattern.MatchString(branch) || strings.Contains(branch, "..") || strings.HasPrefix(branch, "-") ||
		strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") || len(branch) > 200 {
		return fmt.Errorf("%w：分支名不对", ErrInvalid)
	}
	dir, err := CleanRepoPath(in.Path)
	if err != nil {
		return err
	}
	switch in.Platform {
	case PlatformAuto, PlatformGitHub, PlatformGitLab, PlatformGitea, PlatformNone:
	default:
		return fmt.Errorf("%w：不认识的平台 %q", ErrInvalid, in.Platform)
	}
	user := strings.TrimSpace(in.Username)
	if len(user) > 100 || strings.ContainsAny(user, ":/ \t\n") {
		return fmt.Errorf("%w：用户名不对（不能有冒号、斜杠、空格）", ErrInvalid)
	}
	ref := strings.TrimSpace(in.CredentialRef)
	if ref != "" {
		if err := secretref.Validate(ref); err != nil {
			return fmt.Errorf("%w：%v", ErrInvalid, err)
		}
	}
	sched := in.Schedule
	if err := sched.Validate(); err != nil {
		return err
	}
	mode := in.NotifyMode
	switch mode {
	case "":
		mode = NotifyFailure
	case NotifyFailure, NotifyAlways, NotifyNone:
	default:
		return fmt.Errorf("%w：通知方式只能是 failure、always、none", ErrInvalid)
	}
	notifyEnv := strings.TrimSpace(in.NotifyEnvironment)
	if src.Environment != "" {
		notifyEnv = "" // 环境库按本环境的通知规则发
	} else if notifyEnv != "" {
		if _, err := s.inv.Environment(inventory.Scope{ProjectID: src.ProjectID, Environment: notifyEnv}); err != nil {
			return fmt.Errorf("%w：%v", ErrInvalid, err)
		}
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = defaultName(repo, dir)
	}
	if len([]rune(name)) > 100 {
		return fmt.Errorf("%w：名称最多 100 个字", ErrInvalid)
	}
	src.Name, src.RepoURL, src.Branch, src.Path, src.Platform = name, repo, branch, dir, in.Platform
	src.IncludeCode, src.Username, src.CredentialRef = in.IncludeCode, user, ref
	src.Schedule, src.NotifyMode, src.NotifyEnvironment = sched, mode, notifyEnv
	if in.Enabled != nil {
		src.Enabled = *in.Enabled
	}
	return nil
}

// defaultName 没填名称时用“仓库名/目录”，例如 design-docs/网络。
func defaultName(repo, dir string) string {
	name := strings.TrimSuffix(path.Base(strings.TrimRight(repo, "/")), ".git")
	if dir != "" {
		name += "/" + dir
	}
	return name
}

// location 返回按哪个时区算定时：环境库用环境的时区，通用库用“按哪个环境通知”的那个环境，都没有用服务器时区。
func (s *Service) location(src *Source) *time.Location {
	env := src.Environment
	if env == "" {
		env = src.NotifyEnvironment
	}
	if env != "" && s.inv != nil {
		if loc, err := s.inv.Location(inventory.Scope{ProjectID: src.ProjectID, Environment: env}); err == nil {
			return loc
		}
	}
	return time.Local
}

// planNext 按同步时间算下一次定时同步（停用或只手动时为空）。
func (s *Service) planNext(src *Source) {
	if !src.Enabled {
		src.NextRunAt = nil
		return
	}
	src.NextRunAt = src.Schedule.Next(s.now(), s.location(src))
}

// Create 新建来源：绑定文件夹（已有的空文件夹，或在库的根目录新建一个），然后马上排一次同步。
func (s *Service) Create(ctx context.Context, lib rag.Library, in Input, by string) (*Source, *Run, error) {
	src := &Source{ProjectID: lib.ProjectID, Environment: lib.Environment, Enabled: true, CreatedBy: by, UpdatedBy: by}
	if err := s.fill(src, in); err != nil {
		return nil, nil, err
	}
	switch {
	case in.FolderID != nil && strings.TrimSpace(in.NewFolder) != "":
		return nil, nil, fmt.Errorf("%w：绑定已有文件夹和新建文件夹只能选一个", ErrInvalid)
	case in.FolderID != nil:
		src.FolderID = *in.FolderID
	case strings.TrimSpace(in.NewFolder) != "":
		folder, err := s.kb.CreateFolder(ctx, lib, nil, in.NewFolder, by)
		if err != nil {
			return nil, nil, err
		}
		src.FolderID = folder.ID
	default:
		return nil, nil, fmt.Errorf("%w：要选一个文件夹，或填新文件夹的名称", ErrInvalid)
	}
	s.planNext(src)
	var n int64
	if err := s.db.WithContext(ctx).Model(&Source{}).Where("folder_id = ?", src.FolderID).Count(&n).Error; err != nil {
		return nil, nil, err
	}
	if n > 0 {
		return nil, nil, fmt.Errorf("%w：这个文件夹已经绑定了 Git 来源", ErrInvalid)
	}
	if err := s.db.WithContext(ctx).Create(src).Error; err != nil {
		return nil, nil, err
	}
	if err := s.kb.BindSyncFolder(ctx, lib, src.FolderID, src.ID); err != nil {
		s.db.WithContext(ctx).Delete(src) // 绑不上就不留来源记录
		return nil, nil, err
	}
	run, err := s.Trigger(ctx, src.ID, TriggerManual, by)
	if err != nil {
		log.Printf("Git 来源 #%d 绑定后排第一次同步失败：%v", src.ID, err)
	}
	return src, run, nil
}

// Update 修改来源设置（绑定的文件夹不能换；要换就解除绑定再重新绑定）。仓库、分支、目录、是否收代码变了，
// 下次同步不走“提交没变直接跳过”的捷径，逐个文件重新比对。
func (s *Service) Update(ctx context.Context, id uint, in Input, by string) (*Source, error) {
	src, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	before := *src
	if in.Enabled == nil {
		in.Enabled = &src.Enabled
	}
	if err := s.fill(src, in); err != nil {
		return nil, err
	}
	if before.RepoURL != src.RepoURL || before.Branch != src.Branch || before.Path != src.Path || before.IncludeCode != src.IncludeCode {
		src.LastCommit = ""
	}
	src.UpdatedBy = by
	s.planNext(src)
	src.UpdatedAt = s.now()
	// 用结构体更新（schedule 要按 JSON 存，map 更新不走 serializer）；Select 列出的列即使是零值也会写。
	err = s.db.WithContext(ctx).Model(&Source{ID: id}).Select("name", "repo_url", "branch", "path", "platform",
		"include_code", "username", "credential_ref", "schedule", "notify_mode", "notify_environment", "enabled",
		"next_run_at", "last_commit", "updated_by", "updated_at").Updates(src).Error
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// Delete 解除绑定：文件夹变回普通文件夹（同步来的文档留着，可以在页面上改），trash 为 true 时把同步来的文档移进回收站。
// 正在同步时不能解除。返回移进回收站的篇数。
func (s *Service) Delete(ctx context.Context, id uint, trash bool, by string) (*Source, int64, error) {
	src, err := s.Get(ctx, id)
	if err != nil {
		return nil, 0, err
	}
	moved, err := s.kb.UnbindSyncFolder(ctx, src.FolderID, src.ID, trash, by, func(tx *gorm.DB) error {
		var locked Source
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return err
		}
		var running int64
		if err := tx.Model(&Run{}).Where("source_id = ? AND status = ? AND started_at > ?", id, RunRunning,
			s.now().Add(-s.staleAfter())).Count(&running).Error; err != nil {
			return err
		}
		if running > 0 {
			return ErrBusy
		}
		return tx.Delete(&Source{}, id).Error // 同步记录、文件记录跟着删（外键 ON DELETE CASCADE）
	})
	if err != nil {
		return nil, 0, err
	}
	return src, moved, nil
}

// Get 读一个来源，带上正在进行的同步、同步进来的文档篇数和文件夹名称。
func (s *Service) Get(ctx context.Context, id uint) (*Source, error) {
	var src Source
	if err := s.db.WithContext(ctx).First(&src, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	list := []Source{src}
	if err := s.decorate(ctx, list); err != nil {
		return nil, err
	}
	return &list[0], nil
}

// List 列出一个库的来源（environment 为空是项目通用库）。
func (s *Service) List(ctx context.Context, lib rag.Library) ([]Source, error) {
	var list []Source
	if err := s.db.WithContext(ctx).Where("project_id = ? AND environment = ?", lib.ProjectID, lib.Environment).
		Order("id").Find(&list).Error; err != nil {
		return nil, err
	}
	return list, s.decorate(ctx, list)
}

// decorate 填上列表要显示的几项。
func (s *Service) decorate(ctx context.Context, list []Source) error {
	if len(list) == 0 {
		return nil
	}
	ids := make([]uint, len(list))
	folderIDs := make([]uint, len(list))
	for i := range list {
		ids[i], folderIDs[i] = list[i].ID, list[i].FolderID
	}
	db := s.db.WithContext(ctx)
	var active []Run
	if err := db.Where("source_id IN ? AND (status = ? OR (status = ? AND started_at > ?))", ids, RunQueued, RunRunning,
		s.now().Add(-s.staleAfter())).Order("id").Find(&active).Error; err != nil {
		return err
	}
	var counts []struct {
		SourceID uint
		N        int64
	}
	if err := db.Model(&File{}).Select("source_id, count(*) AS n").Where("source_id IN ? AND document_id IS NOT NULL", ids).
		Group("source_id").Scan(&counts).Error; err != nil {
		return err
	}
	var folders []struct {
		ID   uint
		Name string
	}
	if err := db.Table("kb_folders").Select("id, name").Where("id IN ?", folderIDs).Scan(&folders).Error; err != nil {
		return err
	}
	for i := range list {
		src := &list[i]
		for j := range active {
			if active[j].SourceID == src.ID {
				run := active[j]
				src.Running = &run
				break
			}
		}
		for _, c := range counts {
			if c.SourceID == src.ID {
				src.Documents = c.N
			}
		}
		for _, f := range folders {
			if f.ID == src.FolderID {
				src.FolderName = f.Name
			}
		}
	}
	return nil
}

// ---- 触发同步 ----

// Trigger 排一次同步（手动“立即同步”或新绑定后的第一次）。同一个来源同时只能有一次在排队或同步。
func (s *Service) Trigger(ctx context.Context, id uint, trigger, by string) (*Run, error) {
	var run *Run
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var src Source
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&src, id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return err
		}
		var err error
		run, err = s.createRun(tx, &src, trigger, by)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.enqueue(ctx, run)
	return run, nil
}

// createRun 在事务里建一条排队中的同步记录（调用方已锁住来源那一行）。已经有一次在排队或同步时返回 ErrBusy。
func (s *Service) createRun(tx *gorm.DB, src *Source, trigger, by string) (*Run, error) {
	var active int64
	if err := tx.Model(&Run{}).Where("source_id = ? AND (status = ? OR (status = ? AND started_at > ?))",
		src.ID, RunQueued, RunRunning, s.now().Add(-s.staleAfter())).Count(&active).Error; err != nil {
		return nil, err
	}
	if active > 0 {
		return nil, ErrBusy
	}
	run := &Run{SourceID: src.ID, Trigger: trigger, TriggeredBy: by, Status: RunQueued, Items: []Item{}, CreatedAt: s.now()}
	if err := tx.Create(run).Error; err != nil {
		return nil, err
	}
	return run, nil
}

// enqueue 把同步记录排进任务队列；排不上时把记录标成失败（免得一直挡着下一次）。
func (s *Service) enqueue(ctx context.Context, run *Run) {
	if s.queue == nil {
		return
	}
	err := s.queue.Enqueue(ctx, JobKind, jobPayload{RunID: run.ID},
		jobs.Dedupe(fmt.Sprintf("run:%d", run.ID)), jobs.MaxAttempts(1))
	if err != nil {
		now := s.now()
		run.Status, run.Error, run.FinishedAt = RunFailed, "排进任务队列失败："+err.Error(), &now
		s.db.WithContext(ctx).Model(run).Updates(map[string]any{"status": run.Status, "error": run.Error, "finished_at": now})
		return
	}
	if s.worker != nil {
		s.worker.Wake()
	}
}

type jobPayload struct {
	RunID uint `json:"run_id"`
}

// ---- 同步记录 ----

// Runs 列出来源最近的同步记录（不带文件清单）。
func (s *Service) Runs(ctx context.Context, sourceID uint, limit int) ([]Run, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	var runs []Run
	err := s.db.WithContext(ctx).Omit("items").Where("source_id = ?", sourceID).Order("id DESC").Limit(limit).Find(&runs).Error
	for i := range runs {
		runs[i].Items = nil
	}
	return runs, err
}

// Run 读一次同步（带文件清单）。
func (s *Service) Run(ctx context.Context, sourceID, runID uint) (*Run, error) {
	var run Run
	if err := s.db.WithContext(ctx).Where("id = ? AND source_id = ?", runID, sourceID).First(&run).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrRunGone
		}
		return nil, err
	}
	return &run, nil
}

// ---- 文档详情里的“来自 Git” ----

// DocumentInfo 是同步来的文档在详情里显示的来源信息。
type DocumentInfo struct {
	SourceID   uint      `json:"source_id"`
	SourceName string    `json:"source_name"`
	RepoURL    string    `json:"repo_url"`
	Branch     string    `json:"branch"`
	Path       string    `json:"path"` // 仓库里的完整路径
	Commit     string    `json:"commit"`
	Link       string    `json:"link,omitempty"`
	SyncedAt   time.Time `json:"synced_at"`
}

// DocumentInfo 返回文档的 Git 来源；不是同步来的返回 nil。
func (s *Service) DocumentInfo(ctx context.Context, docID uint) (*DocumentInfo, error) {
	var f File
	err := s.db.WithContext(ctx).Where("document_id = ?", docID).First(&f).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var src Source
	if err := s.db.WithContext(ctx).First(&src, f.SourceID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	full := f.Path
	if src.Path != "" {
		full = path.Join(src.Path, f.Path)
	}
	return &DocumentInfo{
		SourceID: src.ID, SourceName: src.Name, RepoURL: src.RepoURL, Branch: src.Branch, Path: full,
		Commit: f.CommitSHA, Link: src.WebLink(f.CommitSHA, f.Path), SyncedAt: f.SyncedAt,
	}, nil
}

// FolderSource 返回绑定在这个文件夹上的来源（只认绑定的那一层，不认同步建出的子文件夹）；没有返回 nil。
func (s *Service) FolderSource(ctx context.Context, folderID uint) (*Source, error) {
	var src Source
	err := s.db.WithContext(ctx).Where("folder_id = ?", folderID).First(&src).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &src, nil
}
