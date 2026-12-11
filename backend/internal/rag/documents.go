package rag

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/docparse"
)

// 文档和版本（见 docs/design/12 3.4 节）。
//
// 改一份文档 = 新建一个版本：
//  1. 内容和最新版本一样 → 不新建，告诉用户“内容没有变化”；
//  2. 否则新建版本、切好片段、算好关键词；
//  3. 没配置向量模型时，在同一个事务里直接把它设为当前版本；
//     配置了向量模型时，先挂在 pending_version_id 上，后台算完向量后再在一个事务里切换（indexer.go）。
//
// 检索永远只查 current_version_id 指向的版本，所以不会出现“一半新一半旧”。

const (
	maxTitleRunes = 200
	maxListItems  = 20 // 适用服务最多填几个
)

// DocumentInput 是新建一篇文档时填写的信息。
type DocumentInput struct {
	ProjectID   string
	Environment string // 放进哪个库：环境 ID 是那个环境的环境库，空是项目通用库（见 model.go 的 Library）
	FolderID    *uint  // 库里的目录，空表示库的根目录
	Title       string
	Services    []string // 适用服务，空表示不限
	Owner       string
	ReviewDays  int // 核实周期（天），0 表示用知识库设置里的默认值
	Content     string
	SourceName  string // 上传的文件名
	Note        string // 这一版改了什么
	// File 是上传的原件（已经存进 filestore），在页面上新建时为空。
	File *FileInfo
	// Parsed 表示 Content 是按原件解析出来的（上传）。
	Parsed bool
	// Format 是正文格式（markdown / code），空表示 markdown；Language 是代码的语言。
	Format    string
	Language  string
	Origin    string // 来源，默认 upload
	OriginRef string
	Draft     bool   // 草稿不会被检索到，审核发布后才进知识库
	Sensitive string // 发现敏感信息时怎么办：""（报错让用户选）、mask（打码）、keep（仍然保存）
	By        string // 操作人
}

// ContentInput 是给已有文档保存新内容时填写的信息。
type ContentInput struct {
	Content    string
	SourceName string
	Note       string
	Sensitive  string
	By         string
	// Upload 为 true 表示内容来自上传的文件，File、Format、Language 按这次上传的填；
	// 为 false（在线编辑）时沿用最新版本的格式，Word/Excel/PPT/PDF 的原件也沿用。
	Upload   bool
	File     *FileInfo
	Format   string
	Language string
	// BaseVersionID 不为空时，只有文档最新的版本还是它才保存，否则返回 ErrSuperseded
	// （图片理解在后台跑的时候，有人上传了新文件或编辑了正文：不能用旧内容盖掉）。
	BaseVersionID *uint
	// System 为 true 表示是程序自动保存的（图片理解完成），不算一次核实，也不改“最后修改人”。
	System bool
	// Parsed 表示 Content 是按原件解析出来的（上传、图片理解、重新解析）；在线编辑为 false。
	Parsed bool
}

// ErrSuperseded 表示文档已经有了更新的版本，这次保存作废。
var ErrSuperseded = errors.New("文档已经有更新的版本")

// FileInfo 是一个版本对应的原件。
type FileInfo struct {
	SHA256 string
	Kind   string
	Size   int64
}

// versionMeta 是新建版本时除正文以外的信息。
type versionMeta struct {
	Parsed     bool
	SourceName string
	Note       string
	Sensitive  []SensitiveCount
	By         string
	File       *FileInfo
	Format     string
	Language   string
}

// MetaInput 是文档的属性（不含正文）。整体替换，没填的字段会被清空。
// 文档在哪个库不算属性：换库用 MoveDocumentToLibrary（libraries.go）。
type MetaInput struct {
	Title      string
	Services   []string
	Owner      string
	ReviewDays int
	By         string
}

// SaveResult 是新建或保存文档的结果。
type SaveResult struct {
	Document  Document         `json:"document"`
	Version   *Version         `json:"version,omitempty"` // 内容没变时为空
	Unchanged bool             `json:"unchanged"`         // 内容和最新版本一样，没有新建版本
	Sensitive []SensitiveCount `json:"sensitive"`         // 这次检测到并处理的敏感信息
}

// DocumentSummary 是文档列表里的一行。
type DocumentSummary struct {
	Document
	CurrentVersionNo int        `json:"current_version_no"`
	ChunkCount       int        `json:"chunk_count"`
	Outdated         bool       `json:"outdated"`   // 超过核实周期没有核实（“可能过期”）
	ReviewDue        *time.Time `json:"review_due"` // 应该在什么时候之前核实
	// Vectors 是当前版本在使用中的向量模型里算了多少向量；为空表示没配置向量模型，只用关键词检索。
	Vectors *VectorCoverage `json:"vectors"`
	// FileKind 是当前版本原件的类型（docx、pdf……），列表上显示图标用；没有原件时为空。
	FileKind string `json:"file_kind"`
	Format   string `json:"format"`
	// FileName 是当前版本上传时的文件名（带扩展名，不带目录），在页面上新建的文档为空；
	// DisplayName 是列表上显示的名字：标题带上扩展名（值班手册.docx），见 DisplayName。
	FileName    string `json:"file_name"`
	DisplayName string `json:"display_name"`
}

// VectorCoverage 说明文档当前版本的片段有多少已经算好向量，用来在页面上确认“改完文档后向量也跟着更新了”。
type VectorCoverage struct {
	Provider string `json:"provider"` // 使用中的向量模型厂商
	Model    string `json:"model"`    // 使用中的向量模型
	Embedded int    `json:"embedded"` // 已经有向量的片段数
	Total    int    `json:"total"`    // 当前版本的片段数
}

// ChunkRef 是片段在原文里的位置，页面用它支持“打开原文”跳到对应段落。
type ChunkRef struct {
	Seq       int    `json:"seq"`
	Heading   string `json:"heading"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Locator   string `json:"locator"`
}

// DocumentView 是打开一篇文档时看到的内容。
type DocumentView struct {
	DocumentSummary
	FolderPath []string `json:"folder_path"`
	// Path 是文档在知识库里的路径，以知识库为根（/运维手册/数据库/主库切换.docx），见 KBPath。
	Path string `json:"path"`
	// Version 是显示的版本：有正在建索引的新版本时显示新版本（刚保存的内容），否则显示当前版本。
	Version *Version   `json:"version"`
	Chunks  []ChunkRef `json:"chunks"`
}

// ListFilter 是文档列表的筛选条件。
type ListFilter struct {
	Library // 只列这个库里的文档
	// InFolder 为 true 时只列 FolderID 这个目录下的文档（FolderID 为空表示库的根目录）；
	// 为 false 时列整个库（例如按标题搜索时）。
	InFolder     bool
	FolderID     *uint
	Query        string // 按标题模糊匹配
	Status       string // draft / published，空表示都要
	OnlyOutdated bool
}

// TrashItem 是回收站里的一篇文档。
type TrashItem struct {
	DocumentSummary
	FolderPath []string  `json:"folder_path"`
	PurgeAt    time.Time `json:"purge_at"` // 到这个时间会被彻底删除
}

// CitationState 是被答复引用过的文档现在的状态，来源卡片用它提示“文档已更新”“文档已删除”，
// 并显示文档现在在哪个库（可能被管理员换过库）。
type CitationState struct {
	DocumentID       uint   `json:"document_id"`
	Title            string `json:"title"`
	CurrentVersionNo int    `json:"current_version_no"`
	Deleted          bool   `json:"deleted"`
	Environment      string `json:"environment"` // 现在所在的库：环境 ID，空表示通用库
}

// CreateDocument 新建一篇文档（上传或在页面上新建）。
func (s *Service) CreateDocument(ctx context.Context, in DocumentInput) (*SaveResult, error) {
	var (
		result *SaveResult
		queued bool
	)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		result, queued, err = s.createDocument(tx, in)
		return err
	})
	if err != nil {
		return nil, err
	}
	if queued {
		s.queueIndex(ctx, result.Document.ID)
	}
	return result, nil
}

// createDocument 在事务里新建文档和第 1 版。返回的 queued 表示需要排一个建索引任务（事务提交后再排）。
func (s *Service) createDocument(tx *gorm.DB, in DocumentInput) (*SaveResult, bool, error) {
	title, err := cleanTitle(in.Title)
	if err != nil {
		return nil, false, err
	}
	if strings.TrimSpace(in.ProjectID) == "" {
		return nil, false, fmt.Errorf("%w：没有指定项目", ErrInvalid)
	}
	content, sensitive, err := prepareContent(in.Content, in.Sensitive)
	if err != nil {
		return nil, false, err
	}
	if in.FolderID != nil {
		if _, err := loadFolder(tx, &Library{ProjectID: in.ProjectID, Environment: in.Environment}, *in.FolderID); err != nil {
			return nil, false, err
		}
	}
	origin := in.Origin
	if origin == "" {
		origin = OriginUpload
	}
	status := StatusPublished
	if in.Draft {
		status = StatusDraft
	}
	now := s.now()
	doc := Document{
		ProjectID:      in.ProjectID,
		Environment:    strings.TrimSpace(in.Environment),
		FolderID:       in.FolderID,
		Title:          title,
		Services:       cleanList(in.Services),
		Owner:          strings.TrimSpace(in.Owner),
		ReviewDays:     max(in.ReviewDays, 0),
		LastVerifiedAt: &now, // 新建的文档视为刚核实过
		Status:         status,
		Origin:         origin,
		OriginRef:      in.OriginRef,
		IndexStatus:    IndexOK,
		CreatedBy:      in.By,
		UpdatedBy:      in.By,
	}
	if err := tx.Create(&doc).Error; err != nil {
		return nil, false, err
	}
	version, err := s.newVersion(tx, &doc, content, versionMeta{
		SourceName: in.SourceName, Note: in.Note, Sensitive: sensitive, By: in.By,
		File: in.File, Format: in.Format, Language: in.Language, Parsed: in.Parsed,
	})
	if err != nil {
		return nil, false, err
	}
	queued, err := s.activateOrQueue(tx, &doc, version)
	if err != nil {
		return nil, false, err
	}
	return &SaveResult{Document: doc, Version: version, Sensitive: sensitive}, queued, nil
}

// SaveContent 给文档保存新内容（在线编辑保存、上传同名文件覆盖、恢复旧版本都走这里）。
// 编辑保存也算一次核实。
func (s *Service) SaveContent(ctx context.Context, docID uint, in ContentInput) (*SaveResult, error) {
	content, sensitive, err := prepareContent(in.Content, in.Sensitive)
	if err != nil {
		return nil, err
	}
	var (
		result = &SaveResult{Sensitive: sensitive}
		queued bool
	)
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		doc, err := lockDocument(tx, docID)
		if err != nil {
			return err
		}
		if in.BaseVersionID != nil {
			if latest := latestVersionID(doc); latest == nil || *latest != *in.BaseVersionID {
				return ErrSuperseded
			}
		}
		meta := versionMeta{SourceName: in.SourceName, Note: in.Note, Sensitive: sensitive, By: in.By,
			File: in.File, Format: in.Format, Language: in.Language, Parsed: in.Parsed}
		// 和最新的版本（正在建索引的新版本，没有就是当前版本）比较，内容一样就不新建。
		if latest := latestVersionID(doc); latest != nil {
			var prev Version
			if err := tx.Select("id", "content_hash", "source_name", "file_sha256", "file_kind", "file_size", "format", "language").
				First(&prev, *latest).Error; err != nil {
				return err
			}
			if prev.ContentHash == hashText(content) && (!in.Upload || sameFile(prev.FileSHA256, in.File)) {
				result.Document = *doc
				result.Unchanged = true
				return nil
			}
			if !in.Upload {
				// 在线编辑：格式和文件名沿用；Word/Excel/PPT/PDF 的原件也沿用（原件不变，只是正文改了）。
				meta.Format, meta.Language = prev.Format, prev.Language
				if meta.SourceName == "" {
					meta.SourceName = prev.SourceName
				}
				if prev.FileSHA256 != nil && docparse.IsBinaryKind(prev.FileKind) {
					meta.File = &FileInfo{SHA256: *prev.FileSHA256, Kind: prev.FileKind, Size: prev.FileSize}
				}
			}
		}
		version, err := s.newVersion(tx, doc, content, meta)
		if err != nil {
			return err
		}
		now := s.now()
		if in.System {
			if err := tx.Model(doc).Updates(map[string]any{"updated_at": now}).Error; err != nil {
				return err
			}
		} else {
			doc.UpdatedBy, doc.LastVerifiedAt = in.By, &now
			if err := tx.Model(doc).Updates(map[string]any{"updated_by": in.By, "last_verified_at": now, "updated_at": now}).Error; err != nil {
				return err
			}
		}
		if queued, err = s.activateOrQueue(tx, doc, version); err != nil {
			return err
		}
		result.Document, result.Version = *doc, version
		return nil
	})
	if err != nil {
		return nil, err
	}
	if queued {
		s.queueIndex(ctx, docID)
	}
	return result, nil
}

// UpdateMeta 修改文档属性（标题、适用服务、负责人、核实周期）。
// 标题参与关键词检索（权重最高），改标题时同时更新片段的关键词。
func (s *Service) UpdateMeta(ctx context.Context, docID uint, in MetaInput) (*Document, error) {
	title, err := cleanTitle(in.Title)
	if err != nil {
		return nil, err
	}
	var doc *Document
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if doc, err = lockDocument(tx, docID); err != nil {
			return err
		}
		titleChanged := doc.Title != title
		doc.Title = title
		doc.Services = cleanList(in.Services)
		doc.Owner = strings.TrimSpace(in.Owner)
		doc.ReviewDays = max(in.ReviewDays, 0)
		doc.UpdatedBy = in.By
		if err := tx.Select("title", "services", "owner", "review_days", "updated_by", "updated_at").
			Updates(doc).Error; err != nil {
			return err
		}
		if titleChanged {
			return s.refreshSearchTokens(tx, doc)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return doc, nil
}

// MoveDocument 在本库里把文档移到另一个目录（folderID 为空表示库的根目录）。换库用 MoveDocumentToLibrary。
func (s *Service) MoveDocument(ctx context.Context, docID uint, folderID *uint, by string) (*Document, error) {
	var doc *Document
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		if doc, err = lockDocument(tx, docID); err != nil {
			return err
		}
		if folderID != nil {
			lib := doc.Library()
			if _, err := loadFolder(tx, &lib, *folderID); err != nil {
				return err
			}
		}
		doc.FolderID, doc.UpdatedBy = folderID, by
		return tx.Model(doc).Updates(map[string]any{"folder_id": folderID, "updated_by": by, "updated_at": s.now()}).Error
	})
	if err != nil {
		return nil, err
	}
	return doc, nil
}

// MarkVerified 把文档标记为“已核实”（核实时间改为现在）。
func (s *Service) MarkVerified(ctx context.Context, docID uint, by string) (*Document, error) {
	var doc *Document
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		if doc, err = lockDocument(tx, docID); err != nil {
			return err
		}
		now := s.now()
		doc.LastVerifiedAt, doc.UpdatedBy = &now, by
		return tx.Model(doc).Updates(map[string]any{"last_verified_at": now, "updated_by": by, "updated_at": now}).Error
	})
	if err != nil {
		return nil, err
	}
	return doc, nil
}

// PublishDraft 审核通过草稿：发布后进入检索。
func (s *Service) PublishDraft(ctx context.Context, docID uint, by string) (*Document, error) {
	var doc *Document
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		if doc, err = lockDocument(tx, docID); err != nil {
			return err
		}
		if doc.Status != StatusDraft {
			return fmt.Errorf("%w：这篇文档不是草稿", ErrInvalid)
		}
		now := s.now()
		doc.Status, doc.LastVerifiedAt, doc.UpdatedBy = StatusPublished, &now, by
		return tx.Model(doc).Updates(map[string]any{
			"status": StatusPublished, "last_verified_at": now, "updated_by": by, "updated_at": now,
		}).Error
	})
	if err != nil {
		return nil, err
	}
	return doc, nil
}

// DeleteDocument 把文档放进回收站（立刻从列表和检索里消失，保留期内可以恢复）。驳回草稿也用它。
func (s *Service) DeleteDocument(ctx context.Context, docID uint, by string) (*Document, error) {
	var doc *Document
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		if doc, err = lockDocument(tx, docID); err != nil {
			return err
		}
		now := s.now()
		doc.DeletedAt, doc.DeletedBy = &now, by
		return tx.Model(doc).Updates(map[string]any{"deleted_at": now, "deleted_by": by}).Error
	})
	if err != nil {
		return nil, err
	}
	return doc, nil
}

// RestoreDocument 从回收站恢复文档（回到它所在库的回收站之前的位置）。原来的目录已经删除时放回库的根目录。
func (s *Service) RestoreDocument(ctx context.Context, docID uint, by string) (*Document, error) {
	var doc Document
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND deleted_at IS NOT NULL", docID).First(&doc).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w（回收站里没有这篇文档）", ErrDocumentNotFound)
			}
			return err
		}
		if doc.FolderID != nil {
			lib := doc.Library()
			if _, err := loadFolder(tx, &lib, *doc.FolderID); errors.Is(err, ErrFolderNotFound) {
				doc.FolderID = nil
			} else if err != nil {
				return err
			}
		}
		doc.DeletedAt, doc.DeletedBy, doc.UpdatedBy = nil, "", by
		return tx.Model(&doc).Updates(map[string]any{
			"deleted_at": nil, "deleted_by": "", "folder_id": doc.FolderID, "updated_by": by, "updated_at": s.now(),
		}).Error
	})
	if err != nil {
		return nil, err
	}
	// 在回收站期间可能换过向量模型，补算一下缺的向量（没缺就什么都不做）。
	if s.hasActiveGeneration(ctx) {
		s.queueIndex(ctx, docID)
	}
	return &doc, nil
}

// PurgeDocument 彻底删除回收站里的一篇文档（连同全部版本和片段），不能恢复。
func (s *Service) PurgeDocument(ctx context.Context, docID uint) (*Document, error) {
	var doc Document
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("id = ? AND deleted_at IS NOT NULL", docID).First(&doc).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w（只能彻底删除回收站里的文档）", ErrDocumentNotFound)
			}
			return err
		}
		return purgeDocuments(tx, []uint{docID})
	})
	if err != nil {
		return nil, err
	}
	return &doc, nil
}

// purgeDocuments 真正删除文档：版本随文档级联删除，片段随版本级联删除。
// 向量按内容哈希存、可能被别的文档共用，由定期清理删除没人用的（indexer.go）。
func purgeDocuments(tx *gorm.DB, ids []uint) error {
	if len(ids) == 0 {
		return nil
	}
	return tx.Where("id IN ?", ids).Delete(&Document{}).Error
}

// ListTrash 列出一个库的回收站里的文档。
func (s *Service) ListTrash(ctx context.Context, lib Library) ([]TrashItem, error) {
	var docs []Document
	if err := s.db.WithContext(ctx).
		Where("project_id = ? AND environment = ? AND deleted_at IS NOT NULL", lib.ProjectID, lib.Environment).
		Order("deleted_at DESC").Find(&docs).Error; err != nil {
		return nil, err
	}
	settings, err := s.retrieval(ctx)
	if err != nil {
		return nil, err
	}
	summaries, err := s.summarize(ctx, docs) // 补上版本号，回收站里显示“第 N 版”
	if err != nil {
		return nil, err
	}
	items := make([]TrashItem, 0, len(docs))
	for _, d := range summaries {
		path, err := s.folderPath(ctx, d.FolderID)
		if err != nil {
			return nil, err
		}
		items = append(items, TrashItem{
			DocumentSummary: d, FolderPath: path,
			PurgeAt: d.DeletedAt.Add(time.Duration(settings.PurgeDays) * 24 * time.Hour),
		})
	}
	return items, nil
}

// ListDocuments 列出文档（不含已删除的）。
func (s *Service) ListDocuments(ctx context.Context, f ListFilter) ([]DocumentSummary, error) {
	q := s.db.WithContext(ctx).Model(&Document{}).
		Where("project_id = ? AND environment = ? AND deleted_at IS NULL", f.ProjectID, f.Environment)
	if f.InFolder {
		if f.FolderID == nil {
			q = q.Where("folder_id IS NULL")
		} else {
			q = q.Where("folder_id = ?", *f.FolderID)
		}
	}
	if text := strings.TrimSpace(f.Query); text != "" {
		q = q.Where("title ILIKE ?", "%"+escapeLike(text)+"%")
	}
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	var docs []Document
	if err := q.Order("title").Find(&docs).Error; err != nil {
		return nil, err
	}
	summaries, err := s.summarize(ctx, docs)
	if err != nil {
		return nil, err
	}
	if !f.OnlyOutdated {
		return summaries, nil
	}
	outdated := summaries[:0]
	for _, d := range summaries {
		if d.Outdated {
			outdated = append(outdated, d)
		}
	}
	return outdated, nil
}

// GetDocument 打开一篇文档：属性、所在目录、显示的版本内容和片段位置。
func (s *Service) GetDocument(ctx context.Context, docID uint) (*DocumentView, error) {
	var doc Document
	if err := s.db.WithContext(ctx).Where("id = ? AND deleted_at IS NULL", docID).First(&doc).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrDocumentNotFound
		}
		return nil, err
	}
	summaries, err := s.summarize(ctx, []Document{doc})
	if err != nil {
		return nil, err
	}
	view := &DocumentView{DocumentSummary: summaries[0], Chunks: []ChunkRef{}}
	if view.FolderPath, err = s.folderPath(ctx, doc.FolderID); err != nil {
		return nil, err
	}
	view.Path = KBPath(view.FolderPath, view.DisplayName)
	if id := latestVersionID(&doc); id != nil {
		var v Version
		if err := s.db.WithContext(ctx).First(&v, *id).Error; err != nil {
			return nil, err
		}
		view.Version = &v
		if err := s.db.WithContext(ctx).Model(&Chunk{}).
			Select("seq", "heading", "start_line", "end_line", "locator").
			Where("version_id = ?", v.ID).Order("seq").Scan(&view.Chunks).Error; err != nil {
			return nil, err
		}
	}
	return view, nil
}

// ListVersions 列出文档的全部版本（不含正文），新的在前。
func (s *Service) ListVersions(ctx context.Context, docID uint) ([]Version, error) {
	if _, err := s.findDocument(ctx, docID, true); err != nil {
		return nil, err
	}
	var versions []Version
	err := s.db.WithContext(ctx).
		Select("id", "document_id", "version_no", "content_hash", "source_name", "note", "sensitive", "chunk_count", "created_by", "created_at",
			"file_sha256", "file_kind", "file_size", "format", "language").
		Where("document_id = ?", docID).Order("version_no DESC").Find(&versions).Error
	return versions, err
}

// GetVersion 读某一版的全文。回收站里的文档也能看（来源卡片要能看到当时引用的原文）。
func (s *Service) GetVersion(ctx context.Context, docID uint, versionNo int) (*Version, error) {
	if _, err := s.findDocument(ctx, docID, true); err != nil {
		return nil, err
	}
	var v Version
	if err := s.db.WithContext(ctx).Where("document_id = ? AND version_no = ?", docID, versionNo).First(&v).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrVersionNotFound
		}
		return nil, err
	}
	return &v, nil
}

// RestoreVersion 恢复到某个旧版本：用旧版本的内容新建一个版本，历史不变。
func (s *Service) RestoreVersion(ctx context.Context, docID uint, versionNo int, by string) (*SaveResult, error) {
	v, err := s.GetVersion(ctx, docID, versionNo)
	if err != nil {
		return nil, err
	}
	// 旧版本当时已经按用户的选择处理过敏感信息，恢复时原样保留。
	in := ContentInput{
		Content: v.Content, SourceName: v.SourceName, Note: fmt.Sprintf("恢复自第 %d 版", versionNo),
		Sensitive: SensitiveKeep, By: by,
		Upload: true, Format: v.Format, Language: v.Language, Parsed: v.Parsed, // 原件和格式都按旧版本的来
	}
	if v.FileSHA256 != nil {
		in.File = &FileInfo{SHA256: *v.FileSHA256, Kind: v.FileKind, Size: v.FileSize}
	}
	return s.SaveContent(ctx, docID, in)
}

// RetryIndex 重新给文档建索引（页面上的“重试”）。
func (s *Service) RetryIndex(ctx context.Context, docID uint) error {
	if _, err := s.findDocument(ctx, docID, false); err != nil {
		return err
	}
	return s.enqueue(ctx, JobIndexDocument, indexPayload{DocumentID: docID}, indexDedupe(docID))
}

// CitationStatus 查一批被引用文档现在的版本号和是否已删除。
func (s *Service) CitationStatus(ctx context.Context, ids []uint) ([]CitationState, error) {
	if len(ids) == 0 {
		return []CitationState{}, nil
	}
	var rows []struct {
		ID          uint
		Title       string
		Environment string
		VersionNo   *int
		DeletedAt   *time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`
		SELECT d.id, d.title, d.environment, v.version_no, d.deleted_at
		FROM kb_documents d LEFT JOIN kb_versions v ON v.id = d.current_version_id
		WHERE d.id IN ?`, ids).Scan(&rows).Error; err != nil {
		return nil, err
	}
	found := map[uint]CitationState{}
	for _, r := range rows {
		state := CitationState{DocumentID: r.ID, Title: r.Title, Deleted: r.DeletedAt != nil, Environment: r.Environment}
		if r.VersionNo != nil {
			state.CurrentVersionNo = *r.VersionNo
		}
		found[r.ID] = state
	}
	out := make([]CitationState, 0, len(ids))
	for _, id := range ids {
		if state, ok := found[id]; ok {
			out = append(out, state)
		} else {
			out = append(out, CitationState{DocumentID: id, Deleted: true}) // 已经被彻底删除
		}
	}
	return out, nil
}

// ---- 内部函数 ----

// newVersion 新建一个版本并切好片段（关键词当场算好，向量由后台任务算）。调用方要先锁住文档行。
func (s *Service) newVersion(tx *gorm.DB, doc *Document, content string, meta versionMeta) (*Version, error) {
	var maxNo int
	if err := tx.Model(&Version{}).Where("document_id = ?", doc.ID).
		Select("coalesce(max(version_no), 0)").Scan(&maxNo).Error; err != nil {
		return nil, err
	}
	format := meta.Format
	if format == "" {
		format = docparse.FormatMarkdown
	}
	pieces := chunkContent(content, format)
	version := Version{
		DocumentID:  doc.ID,
		VersionNo:   maxNo + 1,
		Content:     content,
		ContentHash: hashText(content),
		SourceName:  meta.SourceName,
		Format:      format,
		Language:    meta.Language,
		Note:        strings.TrimSpace(meta.Note),
		Parsed:      meta.Parsed,
		Sensitive:   meta.Sensitive,
		ChunkCount:  len(pieces),
		CreatedBy:   meta.By,
	}
	if meta.File != nil {
		version.FileSHA256 = &meta.File.SHA256
		version.FileKind, version.FileSize = meta.File.Kind, meta.File.Size
	}
	if err := tx.Create(&version).Error; err != nil {
		return nil, err
	}
	if len(pieces) == 0 {
		return &version, nil
	}
	for i := range pieces {
		pieces[i].VersionID = version.ID
		pieces[i].DocumentID = doc.ID
		pieces[i].ContentHash = hashText(embedText(pieces[i].Heading, pieces[i].Content))
		pieces[i].SearchTokens = buildTSVector(doc.Title+" "+pieces[i].Heading, pieces[i].Content)
	}
	if err := tx.CreateInBatches(pieces, 100).Error; err != nil {
		return nil, err
	}
	return &version, nil
}

// activateOrQueue 决定新版本怎么生效：
//   - 没有使用中的向量模型：直接设为当前版本（只用关键词检索）；
//   - 有：挂在 pending_version_id 上，返回 true，由调用方在事务提交后排建索引任务。
func (s *Service) activateOrQueue(tx *gorm.DB, doc *Document, v *Version) (bool, error) {
	var active int64
	if err := tx.Model(&Generation{}).Where("status = ?", GenActive).Count(&active).Error; err != nil {
		return false, err
	}
	if active == 0 {
		doc.CurrentVersionID, doc.PendingVersionID = &v.ID, nil
		doc.IndexStatus, doc.IndexError = IndexOK, ""
		if err := tx.Model(doc).Updates(map[string]any{
			"current_version_id": v.ID, "pending_version_id": nil, "index_status": IndexOK, "index_error": "",
		}).Error; err != nil {
			return false, err
		}
		return false, pruneChunks(tx, doc.ID, v.ID)
	}
	doc.PendingVersionID = &v.ID
	doc.IndexStatus, doc.IndexError = IndexPending, ""
	if err := tx.Model(doc).Updates(map[string]any{
		"pending_version_id": v.ID, "index_status": IndexPending, "index_error": "",
	}).Error; err != nil {
		return false, err
	}
	// 之前还没生效的版本（连续保存了两次）用不到了，删掉它的片段，只留当前版本和新版本的。
	keep := []uint{v.ID}
	if doc.CurrentVersionID != nil {
		keep = append(keep, *doc.CurrentVersionID)
	}
	return true, pruneChunks(tx, doc.ID, keep...)
}

// pruneChunks 删除文档里除 keep 以外版本的片段。旧版本的正文还在版本表里，恢复时会重新切块。
func pruneChunks(tx *gorm.DB, docID uint, keep ...uint) error {
	return tx.Where("document_id = ? AND version_id NOT IN ?", docID, keep).Delete(&Chunk{}).Error
}

// refreshSearchTokens 按新标题重算当前版本和待生效版本的片段关键词。
func (s *Service) refreshSearchTokens(tx *gorm.DB, doc *Document) error {
	var chunks []Chunk
	if err := tx.Where("document_id = ?", doc.ID).Find(&chunks).Error; err != nil {
		return err
	}
	for _, c := range chunks {
		tokens := buildTSVector(doc.Title+" "+c.Heading, c.Content)
		if err := tx.Model(&Chunk{}).Where("id = ?", c.ID).Update("search_tokens", tokens).Error; err != nil {
			return err
		}
	}
	return nil
}

// summarize 给文档补上当前版本号、片段数和“可能过期”标记。
func (s *Service) summarize(ctx context.Context, docs []Document) ([]DocumentSummary, error) {
	out := make([]DocumentSummary, len(docs))
	if len(docs) == 0 {
		return out, nil
	}
	settings, err := s.retrieval(ctx)
	if err != nil {
		return nil, err
	}
	// versionIDs 是当前版本（算向量覆盖用）；infoIDs 再加上正在建索引的新版本（文件名按最新的一版显示）。
	var versionIDs, infoIDs []uint
	for _, d := range docs {
		if d.CurrentVersionID != nil {
			versionIDs = append(versionIDs, *d.CurrentVersionID)
		}
		if id := latestVersionID(&d); id != nil {
			infoIDs = append(infoIDs, *id)
		}
	}
	infoIDs = append(infoIDs, versionIDs...)
	type versionInfo struct {
		ID         uint
		VersionNo  int
		ChunkCount int
		SourceName string
		FileKind   string
		Format     string
	}
	infos := map[uint]versionInfo{}
	if len(infoIDs) > 0 {
		var rows []versionInfo
		if err := s.db.WithContext(ctx).Model(&Version{}).Select("id", "version_no", "chunk_count", "source_name", "file_kind", "format").
			Where("id IN ?", infoIDs).Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			infos[r.ID] = r
		}
	}
	coverage, gen, err := s.vectorCoverage(ctx, versionIDs)
	if err != nil {
		return nil, err
	}
	now := s.now()
	for i, d := range docs {
		out[i].Document = d
		out[i].DisplayName = d.Title
		if d.CurrentVersionID != nil {
			info := infos[*d.CurrentVersionID]
			out[i].CurrentVersionNo, out[i].ChunkCount = info.VersionNo, info.ChunkCount
			out[i].FileKind, out[i].Format = info.FileKind, info.Format
		}
		if id := latestVersionID(&d); id != nil {
			latest := infos[*id]
			out[i].FileName, out[i].DisplayName = FileName(latest.SourceName), DisplayName(d.Title, latest.SourceName)
		}
		if gen != nil {
			c := coverage[ptrValue(d.CurrentVersionID)]
			out[i].Vectors = &VectorCoverage{Provider: gen.Provider, Model: gen.Model, Embedded: c.Embedded, Total: c.Total}
		}
		due := reviewDue(d, settings.ReviewDays)
		out[i].ReviewDue = &due
		out[i].Outdated = d.Status == StatusPublished && now.After(due)
	}
	return out, nil
}

// vectorCoverage 统计每个版本有几段、其中几段在使用中的代次里已经有向量。
// 没有使用中的向量模型时返回空的代次（只用关键词检索）。
func (s *Service) vectorCoverage(ctx context.Context, versionIDs []uint) (map[uint]VectorCoverage, *Generation, error) {
	gen, err := s.generationByStatus(ctx, GenActive)
	if err != nil || gen == nil {
		return nil, nil, err
	}
	out := map[uint]VectorCoverage{}
	if len(versionIDs) == 0 {
		return out, gen, nil
	}
	var rows []struct {
		VersionID uint
		Total     int
		Embedded  int
	}
	if err := s.db.WithContext(ctx).Raw(`
		SELECT c.version_id, count(*) AS total,
		       count(*) FILTER (WHERE EXISTS (
		           SELECT 1 FROM kb_embeddings e WHERE e.generation_id = ? AND e.content_hash = c.content_hash)) AS embedded
		FROM kb_chunks c
		WHERE c.version_id IN ?
		GROUP BY c.version_id`, gen.ID, versionIDs).Scan(&rows).Error; err != nil {
		return nil, nil, err
	}
	for _, r := range rows {
		out[r.VersionID] = VectorCoverage{Embedded: r.Embedded, Total: r.Total}
	}
	return out, gen, nil
}

// ptrValue 返回指针指向的值，空指针返回 0。
func ptrValue(p *uint) uint {
	if p == nil {
		return 0
	}
	return *p
}

// reviewDue 算出文档应该在什么时候之前核实：最后核实时间（没有就用创建时间）+ 核实周期。
func reviewDue(d Document, defaultDays int) time.Time {
	base := d.CreatedAt
	if d.LastVerifiedAt != nil {
		base = *d.LastVerifiedAt
	}
	days := d.ReviewDays
	if days <= 0 {
		days = defaultDays
	}
	return base.Add(time.Duration(days) * 24 * time.Hour)
}

// findDocument 读一篇文档；withDeleted 为 true 时回收站里的也算。
func (s *Service) findDocument(ctx context.Context, docID uint, withDeleted bool) (*Document, error) {
	var doc Document
	q := s.db.WithContext(ctx).Where("id = ?", docID)
	if !withDeleted {
		q = q.Where("deleted_at IS NULL")
	}
	if err := q.First(&doc).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrDocumentNotFound
		}
		return nil, err
	}
	return &doc, nil
}

// lockDocument 在事务里读一篇没删除的文档并锁住这一行，防止两个人同时保存时版本号冲突。
func lockDocument(tx *gorm.DB, docID uint) (*Document, error) {
	var doc Document
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ? AND deleted_at IS NULL", docID).First(&doc).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrDocumentNotFound
		}
		return nil, err
	}
	return &doc, nil
}

// latestVersionID 返回文档最新的版本：有待生效的新版本就是它，否则是当前版本。
func latestVersionID(doc *Document) *uint {
	if doc.PendingVersionID != nil {
		return doc.PendingVersionID
	}
	return doc.CurrentVersionID
}

// queueIndex 排一个建索引任务。排不上时只记日志：文档已经保存好了，页面会显示“索引中”，可以点重试。
func (s *Service) queueIndex(ctx context.Context, docID uint) {
	if err := s.enqueue(ctx, JobIndexDocument, indexPayload{DocumentID: docID}, indexDedupe(docID)); err != nil {
		s.log.Warn("排知识库索引任务失败", "document_id", docID, "error", err)
	}
}

// prepareContent 统一换行、检查是否为空、按选择处理敏感信息。
func prepareContent(content, sensitiveMode string) (string, []SensitiveCount, error) {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if strings.TrimSpace(content) == "" {
		return "", nil, fmt.Errorf("%w：内容不能为空", ErrInvalid)
	}
	if len(content) > MaxContentBytes {
		return "", nil, fmt.Errorf("%w：内容超过 %d MB", ErrInvalid, MaxContentBytes>>20)
	}
	return applySensitivePolicy(content, sensitiveMode)
}

// cleanTitle 检查标题：不能为空，不超过 200 字。
func cleanTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return "", fmt.Errorf("%w：标题不能为空", ErrInvalid)
	}
	if utf8.RuneCountInString(title) > maxTitleRunes {
		return "", fmt.Errorf("%w：标题不能超过 %d 个字", ErrInvalid, maxTitleRunes)
	}
	return title, nil
}

// cleanList 去掉空白和重复项（适用服务）。
func cleanList(items []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
		if len(out) == maxListItems {
			break
		}
	}
	return out
}

// embedText 是送去算向量的文字：章节标题路径 + 正文（不含文档标题，改标题不用重算向量）。
func embedText(heading, content string) string {
	if heading == "" {
		return content
	}
	return heading + "\n\n" + content
}

// hashText 返回文字的 SHA-256（十六进制）。
func hashText(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// escapeLike 转义 LIKE 里的通配符。
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// CreateIncidentDraft 把已解决的故障写成草稿，放进故障所在环境的环境库的“故障复盘”目录（incident.DraftWriter）。
// 草稿不会被检索到，运维审核发布后才进知识库；内容里的敏感信息自动打码。
func (s *Service) CreateIncidentDraft(ctx context.Context, projectID, environment, title, content, originRef, by string) (uint, error) {
	var (
		result *SaveResult
		queued bool
	)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		lib := Library{ProjectID: projectID, Environment: environment}
		folderID, err := s.ensureFolderPath(tx, lib, nil, []string{FolderIncidents}, by)
		if err != nil {
			return err
		}
		result, queued, err = s.createDocument(tx, DocumentInput{
			ProjectID: projectID, Environment: environment, FolderID: folderID, Title: truncateRunes(title, maxTitleRunes), Content: content,
			Origin: OriginIncident, OriginRef: originRef, Draft: true, Sensitive: SensitiveMask,
			Note: "故障解决时自动生成", By: by,
		})
		return err
	})
	if err != nil {
		return 0, err
	}
	if queued {
		s.queueIndex(ctx, result.Document.ID)
	}
	return result.Document.ID, nil
}

// sameFile 判断版本的原件和这次上传的是不是同一个。
func sameFile(prev *string, file *FileInfo) bool {
	if prev == nil || file == nil {
		return prev == nil && file == nil
	}
	return *prev == file.SHA256
}
