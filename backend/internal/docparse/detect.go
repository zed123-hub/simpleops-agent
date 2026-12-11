package docparse

import (
	"archive/zip"
	"bytes"
	"errors"
	"path"
	"strings"
)

// 按文件内容判断类型（不只看扩展名）：改了扩展名的程序、压缩包不会被当成文档。

var (
	magicPDF  = []byte("%PDF-")
	magicZip  = []byte("PK\x03\x04")
	magicOLE  = []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1} // 旧版 Office（.doc .xls .ppt）
	magicPNG  = []byte("\x89PNG\r\n\x1a\n")
	magicJPEG = []byte{0xFF, 0xD8, 0xFF}
	magicGIF  = []byte("GIF8")
	magicBMP  = []byte("BM")
	magicTIFF = [][]byte{[]byte("II*\x00"), []byte("MM\x00*")}
	magicExe  = [][]byte{[]byte("MZ"), []byte("\x7fELF"), {0xCA, 0xFE, 0xBA, 0xBE}, {0xCF, 0xFA, 0xED, 0xFE}}
)

// 每种文档类型认可的扩展名。
var docExts = map[string][]string{
	KindDocx:  {".docx", ".docm", ".dotx", ".dotm"},
	KindXlsx:  {".xlsx", ".xlsm", ".xltx", ".xltm"},
	KindPptx:  {".pptx", ".pptm", ".potx", ".potm"},
	KindPDF:   {".pdf"},
	KindVisio: {".vsdx", ".vsdm"},
}

// 按扩展名直接拒绝的类型（内容碰巧是文本也不收）。
var (
	imageExts       = setOf(".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".tif", ".tiff", ".svg", ".ico", ".heic", ".heif")
	videoExts       = setOf(".mp4", ".mov", ".avi", ".mkv", ".wmv", ".flv", ".webm", ".mp3", ".wav", ".aac", ".flac", ".m4a")
	legacyVisioExts = setOf(".vsd", ".vss", ".vst")
	binaryExts      = setOf(".exe", ".dll", ".so", ".dylib", ".bin", ".iso", ".img", ".tar", ".gz", ".tgz", ".bz2", ".xz",
		".7z", ".rar", ".zip", ".jar", ".war", ".class", ".o", ".a", ".pyc", ".msi", ".deb", ".rpm", ".dmg")
)

func setOf(items ...string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, i := range items {
		out[i] = true
	}
	return out
}

// ErrVideo 表示音视频文件（不支持）。
var ErrVideo = errors.New("音频、视频文件不支持")

// Detect 判断文件类型。不支持的类型返回带原因的错误。
func Detect(name string, data []byte) (string, error) {
	ext := strings.ToLower(path.Ext(name))
	if _, ok := embeddedDrawio(data); ok { // draw.io 导出的 PNG / SVG（带图数据）
		return KindDrawio, nil
	}
	switch {
	case imageExts[ext]:
		return "", ErrImage
	case videoExts[ext]:
		return "", ErrVideo
	case binaryExts[ext]:
		return "", ErrBinary
	}
	switch {
	case bytes.HasPrefix(data, magicPDF):
		return checkExt(name, ext, KindPDF, "PDF")
	case bytes.HasPrefix(data, magicZip):
		kind := ooxmlKind(data)
		if kind == "" {
			return "", &MismatchError{Name: name, Actual: "zip 压缩包"}
		}
		return checkExt(name, ext, kind, kindLabel(kind))
	case bytes.HasPrefix(data, magicOLE):
		if legacyVisioExts[ext] {
			return "", ErrLegacyVisio
		}
		return "", ErrLegacyOffice
	case isImage(data):
		return "", ErrImage
	case hasAnyPrefix(data, magicExe):
		return "", ErrBinary
	}
	// 其余按文本文件处理：先确认真的是文本。
	if !looksLikeText(data) {
		if _, isDoc := extToDocKind(ext); isDoc {
			return "", &MismatchError{Name: name, Actual: "不是 Office / PDF 文件"}
		}
		if drawioExts[ext] {
			return "", &MismatchError{Name: name, Actual: "不是 draw.io 文件"}
		}
		return "", ErrBinary
	}
	if kind, isDoc := extToDocKind(ext); isDoc {
		return "", &MismatchError{Name: name, Actual: "文本文件，不是 " + kindLabel(kind)}
	}
	if drawioExts[ext] || (ext == ".xml" && looksLikeDrawioXML(data)) {
		return KindDrawio, nil
	}
	switch ext {
	case ".md", ".markdown", ".txt", ".text":
		return KindMarkdown, nil
	case ".csv", ".tsv":
		return KindCSV, nil
	}
	return KindCode, nil
}

// KindByName 只看文件名猜类型（不读内容），用于 Git 同步时先挑出要收的文件：
// 图片、音视频、程序和压缩包、旧版 Office 返回空；其余文本类按扩展名分成 markdown、csv、代码。
// 真正导入时仍按内容用 Detect 判断。
func KindByName(name string) string {
	lower := strings.ToLower(name)
	ext := path.Ext(lower)
	if strings.HasSuffix(lower, ".drawio.png") || strings.HasSuffix(lower, ".drawio.svg") || drawioExts[ext] {
		return KindDrawio
	}
	if kind, ok := extToDocKind(ext); ok {
		return kind
	}
	switch {
	case imageExts[ext], videoExts[ext], binaryExts[ext], legacyVisioExts[ext]:
		return ""
	case ext == ".doc" || ext == ".xls" || ext == ".ppt":
		return ""
	}
	switch ext {
	case ".md", ".markdown", ".txt", ".text":
		return KindMarkdown
	case ".csv", ".tsv":
		return KindCSV
	}
	return KindCode
}

// checkExt 确认扩展名和内容判断出的类型一致。
func checkExt(name, ext, kind, label string) (string, error) {
	for _, e := range docExts[kind] {
		if e == ext {
			return kind, nil
		}
	}
	return "", &MismatchError{Name: name, Actual: label}
}

func extToDocKind(ext string) (string, bool) {
	for kind, exts := range docExts {
		for _, e := range exts {
			if e == ext {
				return kind, true
			}
		}
	}
	return "", false
}

// ooxmlKind 看 zip 里有没有 Word / Excel / PPT 的主文件。
func ooxmlKind(data []byte) string {
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ""
	}
	for _, f := range reader.File {
		switch f.Name {
		case "word/document.xml":
			return KindDocx
		case "xl/workbook.xml":
			return KindXlsx
		case "ppt/presentation.xml":
			return KindPptx
		case "visio/document.xml":
			return KindVisio
		}
	}
	return ""
}

func isImage(data []byte) bool {
	if bytes.HasPrefix(data, magicPNG) || bytes.HasPrefix(data, magicJPEG) || bytes.HasPrefix(data, magicGIF) {
		return true
	}
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return true
	}
	if bytes.HasPrefix(data, magicBMP) && len(data) > 14 && data[6] == 0 && data[7] == 0 && data[8] == 0 && data[9] == 0 {
		return true
	}
	return hasAnyPrefix(data, magicTIFF)
}

func hasAnyPrefix(data []byte, prefixes [][]byte) bool {
	for _, p := range prefixes {
		if bytes.HasPrefix(data, p) {
			return true
		}
	}
	return false
}

// looksLikeText 判断是不是文本文件：前 8KB 里没有 NUL 字节，并且能按 UTF-8 或 GB18030 解码。
func looksLikeText(data []byte) bool {
	head := data
	if len(head) > 8192 {
		head = head[:8192]
	}
	// UTF-16 带 BOM 的文本（Windows 有时会存成这样）也算文本，解码时处理。
	if bytes.HasPrefix(head, []byte{0xFF, 0xFE}) || bytes.HasPrefix(head, []byte{0xFE, 0xFF}) {
		return true
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return false
	}
	_, err := DecodeText(trimToRune(head))
	return err == nil
}

// trimToRune 去掉末尾被截断的半个字符（检查前 8KB 时用）。
func trimToRune(b []byte) []byte {
	for i := 0; i < 4 && len(b) > 0; i++ {
		if _, err := DecodeText(b); err == nil {
			return b
		}
		b = b[:len(b)-1]
	}
	return b
}

func kindLabel(kind string) string {
	switch kind {
	case KindDocx:
		return "Word 文档"
	case KindXlsx:
		return "Excel 表格"
	case KindPptx:
		return "PPT 演示文稿"
	case KindPDF:
		return "PDF"
	case KindVisio:
		return "Visio 图"
	case KindDrawio:
		return "draw.io 图"
	}
	return kind
}
