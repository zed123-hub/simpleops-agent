package kbsync

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/docparse"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
)

// 本文件是一次同步怎么做：查最新提交 → 浅克隆 → 按内容哈希逐个比对 → 新建 / 存新版本 / 移进回收站 → 记结果 → 通知。

// syncBy 是同步来的文档版本记的“谁改的”。
const syncBy = "Git 同步"

// collected 是默认收的文件类型：Word、Excel、PPT、PDF、Markdown 和文本、CSV、draw.io 和 Visio 图。
// 代码、脚本、配置文件只在来源勾选“也收代码”时收（代码一般用 Git MCP 现查，见 docs/design/26）。
var collected = map[string]bool{
	docparse.KindMarkdown: true, docparse.KindCSV: true, docparse.KindDocx: true, docparse.KindXlsx: true,
	docparse.KindPptx: true, docparse.KindPDF: true, docparse.KindDrawio: true, docparse.KindVisio: true,
}

// wanted 判断这个文件收不收。
func wanted(p string, includeCode bool) bool {
	kind := docparse.KindByName(p)
	return collected[kind] || (includeCode && kind == docparse.KindCode)
}

// handleJob 是任务队列里 kb.git_sync 的处理函数。同步本身的失败记在同步记录上，不让队列重试。
func (s *Service) handleJob(ctx context.Context, job *jobs.Job) error {
	var p jobPayload
	if err := job.Decode(&p); err != nil {
		return jobs.Permanent(err)
	}
	return s.Execute(ctx, p.RunID)
}

// Execute 执行一次排好的同步（测试直接调用）。记录已经结束或来源已删除时什么也不做。
func (s *Service) Execute(ctx context.Context, runID uint) error {
	run, src, err := s.begin(ctx, runID)
	if err != nil || run == nil {
		return err
	}
	syncCtx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	cause := s.syncOnce(syncCtx, src, run)
	if cause != nil && errors.Is(syncCtx.Err(), context.DeadlineExceeded) {
		cause = fmt.Errorf("同步超过 %d 分钟没做完，已停止（做完的部分保留，下次接着比对）", int(s.cfg.Timeout/time.Minute))
	}
	s.finish(ctx, src, run, cause)
	s.notifyRun(ctx, src, run)
	return nil
}

// begin 把排队中的记录标成“同步中”。
func (s *Service) begin(ctx context.Context, runID uint) (*Run, *Source, error) {
	var run Run
	var src Source
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.First(&run, runID).Error; err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&src, run.SourceID).Error; err != nil {
			return err
		}
		if run.Status != RunQueued && run.Status != RunRunning {
			return gorm.ErrRecordNotFound
		}
		now := s.now()
		run.Status, run.StartedAt = RunRunning, &now
		return tx.Model(&run).Updates(map[string]any{"status": RunRunning, "started_at": now}).Error
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	run.Items = []Item{}
	run.CreatedCount, run.UpdatedCount, run.DeletedCount = 0, 0, 0
	run.UnchangedCount, run.SkippedCount, run.FailedCount, run.IgnoredCount = 0, 0, 0, 0
	return &run, &src, nil
}

// syncOnce 做一次同步，结果计在 run 上。返回的错误表示整次没同步成（个别文件失败只计数）。
func (s *Service) syncOnce(ctx context.Context, src *Source, run *Run) error {
	head, err := remoteHead(ctx, src)
	if err != nil {
		return err
	}
	run.CommitSHA = head
	db := s.db.WithContext(ctx)
	// 提交没变、上次全部成功：不用下载，直接算“没变”。
	if head == src.LastCommit && src.LastStatus == RunDone {
		var n int64
		if err := db.Model(&File{}).Where("source_id = ? AND document_id IS NOT NULL", src.ID).Count(&n).Error; err != nil {
			return err
		}
		run.UnchangedCount = int(n)
		return nil
	}

	snap, err := fetch(ctx, src, s.cfg.WorkDir)
	if err != nil {
		return err
	}
	defer snap.Close()
	run.CommitSHA = snap.commit
	files, err := snap.files()
	if err != nil {
		return fmt.Errorf("列文件失败：%v", err)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })

	var records []File
	if err := db.Where("source_id = ?", src.ID).Find(&records).Error; err != nil {
		return err
	}
	existing := make(map[string]File, len(records))
	var docIDs []uint
	for _, r := range records {
		existing[r.Path] = r
		if r.DocumentID != nil {
			docIDs = append(docIDs, *r.DocumentID)
		}
	}
	alive := map[uint]bool{}
	if len(docIDs) > 0 {
		var ids []uint
		if err := db.Table("kb_documents").Where("id IN ? AND deleted_at IS NULL", docIDs).Pluck("id", &ids).Error; err != nil {
			return err
		}
		for _, id := range ids {
			alive[id] = true
		}
	}

	lib := rag.Library{ProjectID: src.ProjectID, Environment: src.Environment}
	seen := map[string]bool{}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if f.Symlink || !rag.Importable(f.Path) || !wanted(f.Path, src.IncludeCode) {
			run.IgnoredCount++
			continue
		}
		seen[f.Path] = true
		rec, had := existing[f.Path]
		var docID *uint
		if had && rec.DocumentID != nil && alive[*rec.DocumentID] {
			docID = rec.DocumentID
		}
		if had && rec.BlobSHA == f.BlobSHA {
			switch {
			case rec.SkipReason != "":
				run.SkippedCount++
				continue
			case docID != nil:
				run.UnchangedCount++
				continue
			}
		}
		if f.Size > rag.MaxFileBytes {
			reason := fmt.Sprintf("文件 %.1fMB，超过 %dMB 上限", float64(f.Size)/(1<<20), rag.MaxFileBytes>>20)
			s.saveFile(ctx, src, run, f, nil, reason)
			run.SkippedCount++
			run.addItem(Item{Path: f.Path, Action: ActionSkipped, Reason: reason})
			continue
		}
		data, err := f.read()
		if err != nil {
			run.FailedCount++
			run.addItem(Item{Path: f.Path, Action: ActionFailed, Reason: "读文件失败：" + err.Error()})
			continue
		}
		item, err := s.kb.ImportSynced(ctx, rag.SyncedFile{
			Library: lib, RootFolderID: src.FolderID, SourceID: src.ID, Path: f.Path, Data: data,
			Commit: snap.commit, DocumentID: docID, By: syncBy,
		})
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			run.FailedCount++
			run.addItem(Item{Path: f.Path, Action: ActionFailed, Reason: err.Error()})
			continue
		}
		switch item.Action {
		case rag.UploadSkipped:
			s.saveFile(ctx, src, run, f, nil, item.Reason)
			run.SkippedCount++
			run.addItem(Item{Path: f.Path, Action: ActionSkipped, Reason: item.Reason})
		case rag.UploadCreated:
			s.saveFile(ctx, src, run, f, &item.DocumentID, "")
			run.CreatedCount++
			run.addItem(Item{Path: f.Path, Action: ActionCreated, DocumentID: item.DocumentID, Reason: warnings(item)})
		case rag.UploadUpdated:
			s.saveFile(ctx, src, run, f, &item.DocumentID, "")
			run.UpdatedCount++
			run.addItem(Item{Path: f.Path, Action: ActionUpdated, DocumentID: item.DocumentID, Reason: warnings(item)})
		default: // 内容哈希变了但解析出的正文没变（例如只改了 Word 的作者信息）
			s.saveFile(ctx, src, run, f, &item.DocumentID, "")
			run.UnchangedCount++
		}
	}

	// 仓库里没有了（删掉、改名、或改成不收的类型）：文档移进回收站。
	paths := make([]string, 0, len(existing))
	for p := range existing {
		if !seen[p] {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	for _, p := range paths {
		rec := existing[p]
		if rec.DocumentID != nil {
			moved, err := s.kb.TrashSynced(ctx, *rec.DocumentID, syncBy)
			if err != nil {
				run.FailedCount++
				run.addItem(Item{Path: p, Action: ActionFailed, DocumentID: *rec.DocumentID, Reason: "移进回收站失败：" + err.Error()})
				continue
			}
			if moved {
				run.DeletedCount++
				run.addItem(Item{Path: p, Action: ActionDeleted, DocumentID: *rec.DocumentID})
			}
		}
		if err := db.Where("source_id = ? AND path = ?", src.ID, p).Delete(&File{}).Error; err != nil {
			return err
		}
	}
	return nil
}

// warnings 把导入时的提示（敏感信息打码、只导入了一部分）拼成一句。
func warnings(item rag.UploadItem) string {
	parts := append([]string{}, item.Warnings...)
	n := 0
	for _, c := range item.Sensitive {
		n += c.Count
	}
	if n > 0 {
		parts = append(parts, fmt.Sprintf("有 %d 处敏感信息已打码", n))
	}
	if item.ImagesPending > 0 {
		parts = append(parts, fmt.Sprintf("%d 张图片在后台识别", item.ImagesPending))
	}
	return strings.Join(parts, "；")
}

// saveFile 记下文件这次的哈希和对应的文档。
func (s *Service) saveFile(ctx context.Context, src *Source, run *Run, f repoFile, docID *uint, skip string) {
	rec := File{SourceID: src.ID, Path: f.Path, BlobSHA: f.BlobSHA, DocumentID: docID, SkipReason: skip,
		CommitSHA: run.CommitSHA, SyncedAt: s.now()}
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "source_id"}, {Name: "path"}},
		DoUpdates: clause.AssignmentColumns([]string{"blob_sha", "document_id", "skip_reason", "commit_sha", "synced_at"}),
	}).Create(&rec).Error
	if err != nil {
		log.Printf("Git 来源 #%d 记文件 %s 失败：%v", src.ID, f.Path, err)
	}
}

// finish 写同步结果，更新来源的“上次同步”。
func (s *Service) finish(ctx context.Context, src *Source, run *Run, cause error) {
	now := s.now()
	run.FinishedAt = &now
	switch {
	case cause != nil:
		run.Status, run.Error = RunFailed, cause.Error()
	case run.FailedCount > 0:
		run.Status = RunPartial
	default:
		run.Status = RunDone
	}
	db := s.db.WithContext(context.WithoutCancel(ctx))
	if run.Items == nil {
		run.Items = []Item{}
	}
	// 用结构体更新（items 要按 JSON 存，map 更新不走 serializer）。
	db.Model(run).Select("status", "commit_sha", "error", "finished_at", "items", "created_count", "updated_count",
		"deleted_count", "unchanged_count", "skipped_count", "failed_count", "ignored_count").Updates(run)
	updates := map[string]any{"last_status": run.Status, "last_error": run.Error}
	if run.Status != RunFailed {
		updates["last_commit"], updates["last_synced_at"] = run.CommitSHA, now
		src.LastCommit, src.LastSyncedAt = run.CommitSHA, &now
	}
	src.LastStatus, src.LastError = run.Status, run.Error
	db.Model(&Source{}).Where("id = ?", src.ID).Updates(updates)
}

// ---- 定时 ----

// catchupAfter：到点后超过这么久才轮到，就算“补跑”（服务那时没在运行）。
const catchupAfter = 10 * time.Minute

// Start 启动同步处理器和定时器，直到 ctx 被取消。
func (s *Service) Start(ctx context.Context) {
	if s.worker == nil {
		return
	}
	s.worker.Start(ctx)
	go func() {
		s.tick(ctx)
		ticker := time.NewTicker(s.cfg.Tick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.tick(ctx)
			}
		}
	}()
}

func (s *Service) tick(ctx context.Context) {
	if _, err := s.DispatchDue(ctx); err != nil && ctx.Err() == nil {
		log.Printf("知识库同步定时出错：%v", err)
	}
}

// DispatchDue 把到点的来源排进队列，返回排了几次（测试直接调用）。停机错过的只补一次。
func (s *Service) DispatchDue(ctx context.Context) (int, error) {
	now := s.now()
	var queued []*Run
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var due []Source
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			Where("enabled AND next_run_at IS NOT NULL AND next_run_at <= ?", now).
			Order("next_run_at").Limit(20).Find(&due).Error; err != nil {
			return err
		}
		for i := range due {
			src := &due[i]
			trigger := TriggerSchedule
			if now.Sub(*src.NextRunAt) > catchupAfter {
				trigger = TriggerCatchup
			}
			next := src.Schedule.Next(now, s.location(src))
			if err := tx.Model(&Source{}).Where("id = ?", src.ID).Update("next_run_at", next).Error; err != nil {
				return err
			}
			run, err := s.createRun(tx, src, trigger, "")
			if errors.Is(err, ErrBusy) {
				continue // 上一次（手动的）还没完：这次不排
			}
			if err != nil {
				return err
			}
			queued = append(queued, run)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for _, run := range queued {
		s.enqueue(ctx, run)
	}
	return len(queued), nil
}

// ---- 测试连接 ----

// TestResult 是“测试连接”的结果。
type TestResult struct {
	Commit   string   `json:"commit"`
	Files    int      `json:"files"`     // 会收的文件数
	Ignored  int      `json:"ignored"`   // 不收的文件数
	TooLarge int      `json:"too_large"` // 超过 50MB 的文件数
	Samples  []string `json:"samples"`   // 会收的前几个文件
	Link     string   `json:"link,omitempty"`
}

// Test 用填的设置连一次仓库：分支在不在、目录在不在、会收几个文件。不导入任何东西。
func (s *Service) Test(ctx context.Context, lib rag.Library, in Input) (*TestResult, error) {
	src := &Source{ProjectID: lib.ProjectID, Environment: lib.Environment}
	if err := s.fill(src, in); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	snap, err := fetch(ctx, src, s.cfg.WorkDir)
	if err != nil {
		return nil, err
	}
	defer snap.Close()
	files, err := snap.files()
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	res := &TestResult{Commit: snap.commit, Samples: []string{}}
	for _, f := range files {
		if f.Symlink || !rag.Importable(f.Path) || !wanted(f.Path, src.IncludeCode) {
			res.Ignored++
			continue
		}
		if f.Size > rag.MaxFileBytes {
			res.TooLarge++
			continue
		}
		res.Files++
		if len(res.Samples) < 8 {
			res.Samples = append(res.Samples, f.Path)
		}
		if res.Link == "" {
			res.Link = src.WebLink(snap.commit, f.Path)
		}
	}
	return res, nil
}
