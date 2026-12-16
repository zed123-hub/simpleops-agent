// Package fileview 是“上传的文件”和“原件预览”的公共部分：文件大小上限、上传文件的表示、
// 按工作表看 Excel、看 draw.io / Visio 简图。
//
// 聊天附件（Agent）和知识库平台导入的文档都用它，所以不放在任何一边。
package fileview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/zed123-hub/simpleops-agent/internal/docparse"
	"github.com/zed123-hub/simpleops-agent/internal/filestore"
)

// 文件的限制。
const (
	MaxFileBytes = 50 << 20 // 单个文件 50MB
	// MaxContentBytes 是解析出的文字的上限（知识库一个版本的正文、聊天附件的文字）。
	MaxContentBytes = 5 << 20
)

// UploadedFile 是上传的一个文件。内容要么已经在 Data 里，要么从 Source 按需读取
// （网页上传的大文件在临时文件里，zip 压缩包直接从临时文件里逐个解压，不整个读进内存）。
type UploadedFile struct {
	Name   string // 文件名（zip 里的文件带相对路径，例如 应急预案/磁盘满.md）
	Data   []byte
	Source io.ReaderAt
	Size   int64 // Source 的大小
	// RelPath 是整个文件夹上传时浏览器给的相对路径（例如 运维资料/应急预案/磁盘满.md），
	// 知识库按它建出目录；单独选的文件为空。
	RelPath string
}

// Len 返回文件大小。
func (f UploadedFile) Len() int64 {
	if f.Source != nil {
		return f.Size
	}
	return int64(len(f.Data))
}

// Bytes 把内容读进内存（单个文件最多 MaxFileBytes）。
func (f UploadedFile) Bytes() ([]byte, error) {
	if f.Source == nil {
		return f.Data, nil
	}
	if f.Size > MaxFileBytes {
		return nil, fmt.Errorf("文件超过 %dMB", MaxFileBytes>>20)
	}
	buf := make([]byte, f.Size)
	if _, err := f.Source.ReadAt(buf, 0); err != nil && !errors.Is(err, io.EOF) {
		return nil, errors.New("读取上传的文件失败")
	}
	return buf, nil
}

// ReaderAt 返回按位置读的接口（zip 用）。
func (f UploadedFile) ReaderAt() (io.ReaderAt, int64) {
	if f.Source != nil {
		return f.Source, f.Size
	}
	return bytes.NewReader(f.Data), int64(len(f.Data))
}

// ReadSheet 读 Excel 原件里一个工作表的一屏（预览用），sheet 为空时取第一个可见的工作表。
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

// ReadDiagram 读 draw.io / Visio 原件里一页的简图（预览用），page 从 1 开始。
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
