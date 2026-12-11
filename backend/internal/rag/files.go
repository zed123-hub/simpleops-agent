package rag

import (
	"context"
	"errors"
	"io"
	"strings"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/docparse"
	"github.com/zed123-hub/simpleops-agent/internal/filestore"
)

// 原件的读取（见 docs/design/15）：点开来源时预览“被引用那一版”的原件，或下载原件。
// 原件原样保存、不打码，所以文字版打过码的版本，原件里仍有原文，接口层据此限制谁能看。

// ErrNoFile 表示这一版没有原件（在页面上编写的文字，或旧版本导入的）。
var ErrNoFile = errors.New("这一版没有原件（是在页面上编写的文字）")

// VersionFile 是某一版原件的信息（不含内容）。
type VersionFile struct {
	DocumentID uint   `json:"document_id"`
	Title      string `json:"title"`
	VersionNo  int    `json:"version_no"`
	SourceName string `json:"source_name"` // 上传时的文件名
	SHA256     string `json:"sha256"`
	Kind       string `json:"kind"`
	MIME       string `json:"mime"`
	Size       int64  `json:"size"`
	// Masked 是文字版里打码的处数。原件没有打码，大于 0 时原件里有敏感信息的原文。
	Masked int `json:"masked"`
}

// GetVersionFile 读某一版原件的信息。回收站里的文档也能看（来源卡片要能看到当时引用的原件）。
func (s *Service) GetVersionFile(ctx context.Context, docID uint, versionNo int) (*VersionFile, error) {
	doc, err := s.findDocument(ctx, docID, true)
	if err != nil {
		return nil, err
	}
	var v Version
	err = s.db.WithContext(ctx).Select("id", "version_no", "source_name", "file_sha256", "file_kind", "file_size", "sensitive").
		Where("document_id = ? AND version_no = ?", docID, versionNo).First(&v).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrVersionNotFound
	}
	if err != nil {
		return nil, err
	}
	if v.FileSHA256 == nil {
		return nil, ErrNoFile
	}
	info, err := s.files.Info(ctx, *v.FileSHA256)
	if errors.Is(err, filestore.ErrNotFound) {
		return nil, ErrNoFile
	}
	if err != nil {
		return nil, err
	}
	out := &VersionFile{
		DocumentID: doc.ID, Title: doc.Title, VersionNo: v.VersionNo, SourceName: v.SourceName,
		SHA256: info.SHA256, Kind: info.Kind, MIME: info.MIME, Size: info.Size,
	}
	for _, c := range v.Sensitive {
		if c.Masked {
			out.Masked += c.Count
		}
	}
	return out, nil
}

// WriteFile 把原件内容一块一块地写给 w（不整个读进内存）。
func (s *Service) WriteFile(ctx context.Context, sum string, w io.Writer) error {
	_, err := s.files.WriteTo(ctx, sum, w)
	return err
}

// SheetView 读 Excel 原件里一个工作表的一屏（预览用），sheet 为空时取第一个可见的工作表。
func (s *Service) SheetView(ctx context.Context, f *VersionFile, sheet string, firstRow, limit int) (*docparse.SheetView, error) {
	return ReadSheet(ctx, s.files, f.SHA256, f.Kind, sheet, firstRow, limit)
}

// ReadSheet 是 SheetView 的实现，聊天附件也用它。
func ReadSheet(ctx context.Context, files *filestore.Store, sum, kind, sheet string, firstRow, limit int) (*docparse.SheetView, error) {
	if kind != docparse.KindXlsx {
		return nil, errors.New("只有 Excel 文件能按工作表查看")
	}
	release, err := docparse.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	data, _, err := files.ReadAll(ctx, sum, MaxFileBytes)
	if err != nil {
		return nil, err
	}
	return docparse.ReadSheetView(data, strings.TrimSpace(sheet), firstRow, limit)
}

// DiagramView 读 draw.io / Visio 原件里一页的简图（预览用），page 从 1 开始。
func (s *Service) DiagramView(ctx context.Context, f *VersionFile, page int) (*docparse.DiagramView, error) {
	return ReadDiagram(ctx, s.files, f.SHA256, f.Kind, page)
}

// ReadDiagram 是 DiagramView 的实现，聊天附件也用它。
func ReadDiagram(ctx context.Context, files *filestore.Store, sum, kind string, page int) (*docparse.DiagramView, error) {
	if kind != docparse.KindDrawio && kind != docparse.KindVisio {
		return nil, errors.New("只有 draw.io / Visio 文件能看简图")
	}
	release, err := docparse.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	data, _, err := files.ReadAll(ctx, sum, MaxFileBytes)
	if err != nil {
		return nil, err
	}
	return docparse.ReadDiagramView(kind, data, page)
}

// Files 返回原件存储（聊天附件和知识库共用一份，同一个文件只存一次）。
func (s *Service) Files() *filestore.Store { return s.files }
