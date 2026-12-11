package rag

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/docparse"
)

// 本文件是 Git 同步（internal/kbsync，docs/design/26-知识库更新策略.md）用到的知识库操作：
// 导入仓库里的一个文件、把同步来的文档移进回收站、绑定和解除绑定时标记文件夹，以及判断文件夹是不是同步来的。
//
// 同步来的文档 Origin 是 git、OriginRef 是“来源 ID:仓库路径”；它们所在的文件夹（绑定的文件夹和同步建出的子文件夹）
// 记着 sync_source_id。原件只在 Git 上改，页面上不能手动上传、改正文、移动或删除——这些限制在接口层
// （httpapi 的知识库处理函数）按 SyncedFolder 判断，程序内部（同步本身、图片识别完成后存新版本）不受限制。

// ErrSynced 表示要改的文件夹或文档是从 Git 同步来的，只能在 Git 上改。
var ErrSynced = errors.New("这个文件夹从 Git 同步，内容只能在 Git 仓库里改（改完点“立即同步”或等定时同步）")

// SyncedFile 是要导入的一个仓库文件。
type SyncedFile struct {
	Library
	RootFolderID uint   // 绑定的文件夹
	SourceID     uint   // Git 来源 ID
	Path         string // 相对于绑定目录，例如 网络/vpc.md
	Data         []byte
	Commit       string // 这次同步的提交号（写进版本说明）
	DocumentID   *uint  // 以前同步建的文档；为空或文档已不在就新建
	By           string
}

// ImportSynced 导入仓库里的一个文件：以前同步过的存成新版本（内容没变时不加版本），没有的按目录建出文件夹再新建。
// 敏感信息按批量导入的规则打码。不支持的类型返回 Action=skipped 和原因。
func (s *Service) ImportSynced(ctx context.Context, f SyncedFile) (UploadItem, error) {
	item := UploadItem{Name: f.Path}
	if int64(len(f.Data)) > MaxFileBytes {
		item.Action, item.Reason = UploadSkipped, fmt.Sprintf("文件超过 %dMB", MaxFileBytes>>20)
		return item, nil
	}
	release, err := docparse.Acquire(ctx)
	if err != nil {
		return item, err
	}
	defer release()
	parsed, file, err := s.parseFile(ctx, f.Path, f.Data, &item)
	if err != nil || parsed == nil {
		return item, err
	}
	note := "Git 同步 " + path.Base(f.Path)
	if f.Commit != "" {
		note += "（提交 " + shortSHA(f.Commit) + "）"
	}

	// 以前同步建的文档还在：存新版本。
	var existing *Document
	if f.DocumentID != nil {
		if doc, err := s.findDocument(ctx, *f.DocumentID, false); err == nil && doc.Origin == OriginGit {
			existing = doc
		}
	}
	var saved *SaveResult
	if existing != nil {
		saved, err = s.SaveContent(ctx, existing.ID, ContentInput{
			Content: parsed.Content, SourceName: f.Path, Note: note, Sensitive: SensitiveMask, By: f.By,
			Upload: true, File: file, Format: parsed.Format, Language: parsed.Language, Parsed: true,
		})
	} else {
		var folderID *uint
		title := TitleFromName(f.Path)
		err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var segments []string
			if dir := path.Dir(f.Path); dir != "." && dir != "/" {
				segments = strings.Split(strings.Trim(dir, "/"), "/")
			}
			root := f.RootFolderID
			var err error
			if folderID, err = s.ensureFolderPath(tx, f.Library, &root, segments, f.By); err != nil {
				return err
			}
			// 同步建出的子文件夹也记上来源（只读）。
			if err := markSyncTree(tx, root, f.SourceID); err != nil {
				return err
			}
			// 同一文件夹里已经有同名文档（手册.docx 和 手册.pdf）时用带扩展名的标题。
			var n int64
			if err := tx.Model(&Document{}).Where("folder_id = ? AND title = ? AND deleted_at IS NULL", *folderID, title).
				Count(&n).Error; err != nil {
				return err
			}
			if n > 0 {
				title = FileName(f.Path)
			}
			return nil
		})
		if err != nil {
			return item, err
		}
		saved, err = s.CreateDocument(ctx, DocumentInput{
			ProjectID: f.ProjectID, Environment: f.Environment, FolderID: folderID, Title: title,
			Content: parsed.Content, SourceName: f.Path, Note: note,
			File: file, Format: parsed.Format, Language: parsed.Language, Parsed: true,
			Origin: OriginGit, OriginRef: fmt.Sprintf("%d:%s", f.SourceID, f.Path), Sensitive: SensitiveMask, By: f.By,
		})
	}
	if err != nil {
		return item, err
	}
	s.finishImport(ctx, &item, saved, parsed, existing != nil)
	return item, nil
}

// TrashSynced 把仓库里已经删掉的文件对应的文档移进回收站（不直接删：以前答复引用过的版本还能打开）。
// 文档已经不在（被彻底删除）时什么也不做。
func (s *Service) TrashSynced(ctx context.Context, docID uint, by string) (bool, error) {
	doc, err := s.findDocument(ctx, docID, false)
	if errors.Is(err, ErrDocumentNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := s.DeleteDocument(ctx, doc.ID, by); err != nil {
		return false, err
	}
	return true, nil
}

// BindSyncFolder 把一个文件夹标成从 Git 同步（绑定时调用）：文件夹必须在指定的库里、本身不是同步来的、
// 里面（含子文件夹）还没有文档，免得手动上传的文档和仓库里的混在一起。
func (s *Service) BindSyncFolder(ctx context.Context, lib Library, folderID, sourceID uint) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		folder, err := loadFolder(tx, &lib, folderID)
		if err != nil {
			return err
		}
		if folder.SyncSourceID != nil && *folder.SyncSourceID != sourceID {
			return fmt.Errorf("%w：这个文件夹已经绑定了别的 Git 来源", ErrInvalid)
		}
		if folder.ParentID != nil {
			if parent, err := loadFolder(tx, nil, *folder.ParentID); err == nil && parent.SyncSourceID != nil {
				return fmt.Errorf("%w：这个文件夹在另一个 Git 同步文件夹里面", ErrInvalid)
			}
		}
		ids, err := folderTree(tx, folderID, false)
		if err != nil {
			return err
		}
		var n int64
		if err := tx.Model(&Document{}).Where("folder_id IN ? AND deleted_at IS NULL", ids).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 && folder.SyncSourceID == nil {
			return fmt.Errorf("%w：这个文件夹里已经有 %d 篇文档。请选一个空文件夹，或新建一个文件夹来绑定", ErrInvalid, n)
		}
		return markSyncTree(tx, folderID, sourceID)
	})
}

// UnbindSyncFolder 解除绑定：文件夹和里面的文档变回普通的（可以在页面上改）。
// trash 为 true 时同时把同步来的文档移进回收站。same 在同一个事务里执行（删掉来源记录），
// 保证不会出现“来源没了、文件夹还是只读”。返回移进回收站的篇数。
func (s *Service) UnbindSyncFolder(ctx context.Context, folderID, sourceID uint, trash bool, by string,
	same func(tx *gorm.DB) error) (int64, error) {
	var moved int64
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if same != nil {
			if err := same(tx); err != nil {
				return err
			}
		}
		ids, err := folderTree(tx, folderID, true)
		if err != nil {
			return err
		}
		if trash {
			res := tx.Model(&Document{}).
				Where("folder_id IN ? AND origin = ? AND deleted_at IS NULL", ids, OriginGit).
				Updates(map[string]any{"deleted_at": s.now(), "deleted_by": by})
			if res.Error != nil {
				return res.Error
			}
			moved = res.RowsAffected
		}
		return tx.Model(&Folder{}).Where("id IN ? AND sync_source_id = ?", ids, sourceID).
			Update("sync_source_id", nil).Error
	})
	return moved, err
}

// SyncedFolder 返回文件夹属于哪个 Git 来源（不是同步来的返回 nil）。文件夹不存在时返回 ErrFolderNotFound。
func (s *Service) SyncedFolder(ctx context.Context, folderID uint) (*uint, error) {
	f, err := loadFolder(s.db.WithContext(ctx), nil, folderID)
	if err != nil {
		return nil, err
	}
	return f.SyncSourceID, nil
}

// SyncedDocument 返回文档所在文件夹属于哪个 Git 来源（文档在普通文件夹或未归类时返回 nil）。
// 回收站里的文档也按它原来的文件夹判断。
func (s *Service) SyncedDocument(ctx context.Context, docID uint) (*uint, error) {
	doc, err := s.findDocument(ctx, docID, true)
	if err != nil {
		return nil, err
	}
	if doc.FolderID == nil {
		return nil, nil
	}
	var f Folder
	if err := s.db.WithContext(ctx).Select("id", "sync_source_id").First(&f, *doc.FolderID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return f.SyncSourceID, nil
}

// TreeHasSynced 判断文件夹或它下面的子文件夹里有没有从 Git 同步的（删除、换库前检查）。
func (s *Service) TreeHasSynced(ctx context.Context, folderID uint) (bool, error) {
	db := s.db.WithContext(ctx)
	ids, err := folderTree(db, folderID, false)
	if err != nil {
		return false, err
	}
	var n int64
	err = db.Model(&Folder{}).Where("id IN ? AND sync_source_id IS NOT NULL", ids).Count(&n).Error
	return n > 0, err
}

// inSyncedTree 判断文件夹本身或它的上级有没有从 Git 同步的（批量上传按相对路径找到或建出目录后检查：
// 文件夹上传时外层目录名碰巧和同步文件夹同名，不能把文件放进去）。
func inSyncedTree(tx *gorm.DB, folderID uint) (bool, error) {
	var n int64
	err := tx.Raw(`WITH RECURSIVE up AS (
		SELECT id, parent_id, sync_source_id FROM kb_folders WHERE id = ?
		UNION ALL
		SELECT f.id, f.parent_id, f.sync_source_id FROM kb_folders f JOIN up ON f.id = up.parent_id
	) SELECT count(*) FROM up WHERE sync_source_id IS NOT NULL`, folderID).Scan(&n).Error
	return n > 0, err
}

// InSyncedTree 判断文件夹本身或上级是不是从 Git 同步的（往里新建文档、子文件夹，或把东西移进去前检查）。
func (s *Service) InSyncedTree(ctx context.Context, folderID uint) (bool, error) {
	return inSyncedTree(s.db.WithContext(ctx), folderID)
}

// markSyncTree 把文件夹和它下面全部子文件夹标成属于这个 Git 来源。
func markSyncTree(tx *gorm.DB, folderID, sourceID uint) error {
	ids, err := folderTree(tx, folderID, false)
	if err != nil {
		return err
	}
	return tx.Model(&Folder{}).Where("id IN ? AND (sync_source_id IS NULL OR sync_source_id <> ?)", ids, sourceID).
		Update("sync_source_id", sourceID).Error
}

// Importable 判断仓库里的这个路径要不要看（隐藏文件和目录、__MACOSX、Thumbs.db 这类系统文件不看），
// 和批量上传的规则一样。
func Importable(name string) bool { return importable(name) }

// shortSHA 取提交号的前 8 位。
func shortSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
