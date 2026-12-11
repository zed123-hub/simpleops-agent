package rag

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/docparse"
)

// 上传（见 docs/design/12 3.3 节、docs/design/15）：单个文件、多个文件、整个文件夹、zip 压缩包都走 Upload。
//   - 每个文件先按内容认类型、解析成文字（docparse），原件原样存进 filestore，版本记下原件和文件名；
//   - 文件夹和 zip 里的目录结构建成知识库目录，所有文件共用的最外层目录不建（项目的根目录对应上传到的知识库目录）；
//   - 上传固定进一个库（侧栏当前环境的环境库，或管理员选的项目通用库，见 docs/design/19），目录和同名文档只在这个库里找；
//   - 同一个目录下已有同名（同标题）文档时，保存为它的新版本，而不是再建一篇；
//   - 单个文件发现敏感信息时返回 *SensitiveError，让用户选择；批量和 zip 默认打码，结果里列出来。

// UploadRequest 是一次上传。
type UploadRequest struct {
	Library         // 上传进哪个库
	FolderID  *uint // 库里的哪个目录，空表示库的根目录
	Files     []UploadedFile
	Sensitive string // 敏感信息处理方式；批量和 zip 没选时按打码处理
	Services  []string
	Owner     string
	By        string
}

// 上传结果里每个文件的处理结果。
const (
	UploadCreated   = "created"   // 新建了文档
	UploadUpdated   = "updated"   // 已有同名文档，保存为新版本
	UploadUnchanged = "unchanged" // 已有同名文档且内容没变
	UploadSkipped   = "skipped"   // 不支持的文件类型等，没有导入
	UploadFailed    = "failed"    // 导入出错
)

// UploadItem 是一个文件的处理结果。
type UploadItem struct {
	Name       string           `json:"name"`
	Action     string           `json:"action"`
	DocumentID uint             `json:"document_id,omitempty"`
	VersionNo  int              `json:"version_no,omitempty"`
	Kind       string           `json:"kind,omitempty"`      // 认出的文件类型（docx、pdf、code……）
	Sensitive  []SensitiveCount `json:"sensitive,omitempty"` // 打码或保留的敏感信息
	Warnings   []string         `json:"warnings,omitempty"`  // 解析时的提示（例如只导入了前 N 行）
	// ImagesPending 是要在后台交给图片理解模型识别的图片张数（识别完自动保存成新版本）。
	ImagesPending int    `json:"images_pending,omitempty"`
	Reason        string `json:"reason,omitempty"` // 跳过或失败的原因
}

// UploadResult 是一次上传的汇总。
type UploadResult struct {
	Items  []UploadItem   `json:"items"`
	Counts map[string]int `json:"counts"` // 按 Action 统计
}

// Upload 导入上传的文件。
func (s *Service) Upload(ctx context.Context, req UploadRequest) (*UploadResult, error) {
	if strings.TrimSpace(req.ProjectID) == "" {
		return nil, fmt.Errorf("%w：没有指定项目", ErrInvalid)
	}
	if len(req.Files) == 0 {
		return nil, fmt.Errorf("%w：请选择要上传的文件", ErrInvalid)
	}
	if req.FolderID != nil {
		if _, err := loadFolder(s.db.WithContext(ctx), &req.Library, *req.FolderID); err != nil {
			return nil, err
		}
	}
	result := &UploadResult{Items: []UploadItem{}, Counts: map[string]int{}}
	add := func(item UploadItem) {
		result.Items = append(result.Items, item)
		result.Counts[item.Action]++
	}

	batch := len(req.Files) > 1
	for _, f := range req.Files {
		if strings.EqualFold(path.Ext(f.Name), ".zip") {
			batch = true
		}
	}
	mode := req.Sensitive
	if batch && mode == SensitiveAsk {
		mode = SensitiveMask // 批量导入没法逐个问，默认打码
	}

	// importOne 导入一个文件，把结果记进汇总。单个文件发现敏感信息时把 SensitiveError 交给页面让用户选择。
	var askErr error
	importOne := func(f UploadedFile) {
		item, err := s.uploadOne(ctx, req, f, mode)
		var sensitive *SensitiveError
		if !batch && errors.As(err, &sensitive) {
			askErr = err
			return
		}
		if err != nil {
			item = UploadItem{Name: f.Name, Action: UploadFailed, Reason: err.Error()}
		}
		add(item)
	}

	// 整个文件夹上传：浏览器给的相对路径带着所选文件夹的名字（运维资料/应急预案/磁盘满.md），这一层不建目录。
	var rels []string
	for _, f := range req.Files {
		if rel := CleanRelativePath(f.RelPath); rel != "" {
			rels = append(rels, rel)
		}
	}
	top := commonTopDir(rels)

	for _, f := range req.Files {
		if !strings.EqualFold(path.Ext(f.Name), ".zip") {
			// 整个文件夹上传的文件按相对路径导入（建出目录），单独选的文件只用文件名。
			name := FileName(f.Name)
			if rel := strings.TrimPrefix(CleanRelativePath(f.RelPath), top); rel != "" {
				name = rel
			}
			importOne(UploadedFile{Name: name, Data: f.Data, Source: f.Source, Size: f.Size})
			continue
		}
		// 压缩包：逐个解压、逐个导入，一次只有一个文件在内存里。
		zipName := FileName(f.Name)
		r, size := f.readerAt()
		skipped, err := WalkZip(r, size, importOne)
		for _, sk := range skipped {
			add(UploadItem{Name: zipName + "/" + sk.Name, Action: UploadSkipped, Reason: sk.Reason})
		}
		if err != nil {
			add(UploadItem{Name: zipName, Action: UploadFailed, Reason: err.Error()})
		}
	}
	if askErr != nil {
		return nil, askErr
	}
	return result, nil
}

// uploadOne 导入一个文件：按文件夹或 zip 里的相对目录找到（或建出）目录，同名文档存新版本，否则新建。
func (s *Service) uploadOne(ctx context.Context, req UploadRequest, f UploadedFile, mode string) (UploadItem, error) {
	item := UploadItem{Name: f.Name}
	if f.size() > MaxFileBytes {
		return item, fmt.Errorf("文件超过 %dMB", MaxFileBytes>>20)
	}
	// 一次只解析一个文件（内存预算），排队时用户关了页面就不再等。
	release, err := docparse.Acquire(ctx)
	if err != nil {
		return item, err
	}
	defer release()
	data, err := f.Bytes()
	if err != nil {
		return item, err
	}
	parsed, file, err := s.parseFile(ctx, f.Name, data, &item)
	if err != nil || parsed == nil {
		return item, err
	}
	content := parsed.Content
	title := TitleFromName(f.Name)
	var segments []string // zip 里的相对目录，例如 ["应急预案", "数据库"]
	if dir := path.Dir(f.Name); dir != "." && dir != "/" {
		segments = strings.Split(strings.Trim(dir, "/"), "/")
	}

	// 找目录和同名文档放在一个事务里；真正保存内容走 CreateDocument / SaveContent（它们有自己的事务）。
	var (
		folderID *uint
		existing *Document
	)
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		if folderID, err = s.ensureFolderPath(tx, req.Library, req.FolderID, segments, req.By); err != nil {
			return err
		}
		// 从 Git 同步的文件夹只读：按相对路径落进去的也不行（新建出的目录随事务回滚）。
		if folderID != nil {
			if synced, err := inSyncedTree(tx, *folderID); err != nil {
				return err
			} else if synced {
				return ErrSynced
			}
		}
		// 同目录同名、原件类型也一样的文档当成新版本；类型不同（手册.docx 和 手册.pdf）是两份文档，
		// 这时第二份用带扩展名的标题（手册.pdf），以后再传它会更新这份。
		candidates := []string{title}
		if full := FileName(f.Name); full != title {
			candidates = append(candidates, full)
		}
		free := ""
		for _, candidate := range candidates {
			var doc Document
			q := tx.Where("project_id = ? AND environment = ? AND title = ? AND deleted_at IS NULL",
				req.ProjectID, req.Environment, candidate)
			if folderID == nil {
				q = q.Where("folder_id IS NULL")
			} else {
				q = q.Where("folder_id = ?", *folderID)
			}
			err := q.Order("id").First(&doc).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				if free == "" {
					free = candidate
				}
				continue
			}
			if err != nil {
				return err
			}
			var kinds []string
			if err := tx.Model(&Version{}).Where("document_id = ?", doc.ID).Order("version_no DESC").
				Limit(1).Pluck("COALESCE(file_kind, '')", &kinds).Error; err != nil {
				return err
			}
			if len(kinds) == 0 || fileFamily(kinds[0]) == fileFamily(parsed.Kind) {
				existing = &doc
				return nil
			}
		}
		if free != "" {
			title = free
		} else {
			title = candidates[len(candidates)-1] // 两个名字都被别的类型占了：只好同名
		}
		return nil
	})
	if errors.Is(err, ErrSynced) {
		item.Action, item.Reason = UploadSkipped, ErrSynced.Error()
		return item, nil
	}
	if err != nil {
		return item, err
	}

	var saved *SaveResult
	if existing != nil {
		saved, err = s.SaveContent(ctx, existing.ID, ContentInput{
			Content: content, SourceName: f.Name, Note: "上传 " + path.Base(f.Name), Sensitive: mode, By: req.By,
			Upload: true, File: file, Format: parsed.Format, Language: parsed.Language, Parsed: true,
		})
	} else {
		saved, err = s.CreateDocument(ctx, DocumentInput{
			ProjectID: req.ProjectID, Environment: req.Environment, FolderID: folderID, Title: title,
			Services: req.Services, Owner: req.Owner,
			Content: content, SourceName: f.Name, Note: "上传 " + path.Base(f.Name),
			File: file, Format: parsed.Format, Language: parsed.Language, Parsed: true,
			Origin: OriginUpload, Sensitive: mode, By: req.By,
		})
	}
	if err != nil {
		return item, err
	}
	s.finishImport(ctx, &item, saved, parsed, existing != nil)
	return item, nil
}

// parseFile 解析一个要导入的文件，并把原件存好（上传和 Git 同步共用；调用方已经拿到 docparse.Acquire）。
// 不支持的类型返回 nil、item 里写明跳过的原因；文件本身有问题返回错误。
func (s *Service) parseFile(ctx context.Context, name string, data []byte, item *UploadItem) (*docparse.Result, *FileInfo, error) {
	// 配置了图片理解模型时：图片编号，已经识别过的直接放回原位置，没识别过的等后台识别。
	images := s.imageOptions(ctx)
	parsed, err := docparse.Parse(name, data, docparse.Limits{MaxContentBytes: MaxContentBytes, Images: images})
	if err != nil {
		if unsupported(err) {
			item.Action, item.Reason = UploadSkipped, err.Error()
			return nil, nil, nil
		}
		return nil, nil, err
	}
	item.Kind, item.Warnings = parsed.Kind, parsed.Warnings
	// 先把原件存好（和文档不在一个事务里：万一后面失败，没人引用的原件会被定期清理掉）。
	sum, err := s.files.Put(ctx, nil, data, parsed.Kind, parsed.MIME)
	if err != nil {
		return nil, nil, fmt.Errorf("保存原件失败：%w", err)
	}
	return parsed, &FileInfo{SHA256: sum, Kind: parsed.Kind, Size: int64(len(data))}, nil
}

// finishImport 保存之后的收尾：排图片识别、填结果（新建 / 新版本 / 没变）。
func (s *Service) finishImport(ctx context.Context, item *UploadItem, saved *SaveResult, parsed *docparse.Result, existed bool) {
	item.DocumentID, item.Sensitive = saved.Document.ID, saved.Sensitive
	switch {
	case saved.Version == nil: // 内容没变：图片状态还是上一版的
	case parsed.ImagesPending > 0:
		if err := s.queueImages(ctx, saved.Document.ID, saved.Version.ID, parsed.ImagesPending, time.Time{}); err != nil {
			item.Warnings = append(item.Warnings, "图片识别任务没排上（可以在文档里点“重新解析”）："+err.Error())
		} else {
			item.ImagesPending = parsed.ImagesPending
		}
	default:
		s.settleImages(ctx, saved.Document.ID, len(parsed.ImageRefs))
	}
	switch {
	case saved.Unchanged:
		item.Action = UploadUnchanged
	case existed:
		item.Action, item.VersionNo = UploadUpdated, saved.Version.VersionNo
	default:
		item.Action, item.VersionNo = UploadCreated, saved.Version.VersionNo
	}
}

// fileFamily 把原件类型归类：Markdown/纯文字和没有原件（网页里新建的）算一类，其余按类型本身。
func fileFamily(kind string) string {
	if kind == "" || kind == docparse.KindMarkdown {
		return "text"
	}
	return kind
}

// unsupported 判断是不是“不支持的类型”（跳过并说明原因），而不是文件本身有问题（导入失败）。
func unsupported(err error) bool {
	var mismatch *docparse.MismatchError
	return errors.As(err, &mismatch) || errors.Is(err, docparse.ErrImage) || errors.Is(err, docparse.ErrVideo) ||
		errors.Is(err, docparse.ErrImageFormat) || errors.Is(err, docparse.ErrImageTooLarge) || errors.Is(err, docparse.ErrNoTextLayer) ||
		errors.Is(err, docparse.ErrBinary) || errors.Is(err, docparse.ErrLegacyOffice) || errors.Is(err, docparse.ErrLegacyVisio)
}
