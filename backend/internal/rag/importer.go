package rag

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/zed123-hub/simpleops-agent/internal/docparse"
)

// 导入文件：单个文件、批量文件、zip 压缩包（见 docs/design/12 3.3 节、docs/design/15）。
// 文件怎么变成文字由 docparse 负责（Word、Excel、PPT、PDF、代码、纯文字……）。

// 导入的限制。
const (
	MaxFileBytes       = 50 << 20  // 单个文件 50MB
	MaxZipBytes        = 200 << 20 // 压缩包 200MB（也是一次上传的合计上限）
	MaxZipFiles        = 1000      // 压缩包里最多 1000 个文件
	maxZipUncompressed = 500 << 20 // 解压后合计 500MB（防“压缩炸弹”）
	// MaxContentBytes 是一个版本正文（解析出的文字）的上限。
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
	// 按它建出知识库目录（最外层的“运维资料”不建，见 commonTopDir）；单独选的文件为空。
	RelPath string
}

// size 返回文件大小。
func (f UploadedFile) size() int64 {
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

// readerAt 返回按位置读的接口（zip 用）。
func (f UploadedFile) readerAt() (io.ReaderAt, int64) {
	if f.Source != nil {
		return f.Source, f.Size
	}
	return bytes.NewReader(f.Data), int64(len(f.Data))
}

// TitleFromName 用文件名作为文档标题：Word、PDF 这类文档去掉扩展名（“值班手册”），
// 代码、脚本、配置文件保留扩展名（“deploy.sh”“nginx.conf”），一眼能看出是什么文件。
func TitleFromName(name string) string {
	base := strings.TrimSpace(path.Base(strings.ReplaceAll(name, `\`, "/")))
	if kind, err := docparse.Detect(base, []byte("x")); err == nil && kind == docparse.KindCode {
		return base
	}
	return strings.TrimSpace(strings.TrimSuffix(base, path.Ext(base)))
}

// FileName 去掉文件夹或压缩包里的相对目录，只留文件名：应急预案/主库切换.docx → 主库切换.docx。
func FileName(sourceName string) string {
	name := strings.TrimSpace(strings.ReplaceAll(sourceName, `\`, "/"))
	if name == "" {
		return ""
	}
	return path.Base(name)
}

// DisplayName 是列表、来源、知识库路径里显示的名字：标题带上原件的扩展名（值班手册 → 值班手册.docx），
// 一眼能看出是 Word、Excel 还是 PDF。标题已经带扩展名（代码文件、同名不同类型的第二份）时就是标题本身。
// 没有原件的文档（在页面上新建的、故障复盘草稿）正文是 Markdown，按 .md 显示；
// 但标题自己像带了扩展名（runbook.txt）时不再加。
func DisplayName(title, sourceName string) string {
	ext := path.Ext(FileName(sourceName))
	if sourceName == "" {
		if titleExtPattern.MatchString(path.Ext(title)) {
			return title
		}
		ext = ".md"
	}
	if ext == "" || strings.HasSuffix(strings.ToLower(title), strings.ToLower(ext)) {
		return title
	}
	return title + ext
}

// titleExtPattern 判断标题结尾像不像扩展名：点后面 1～6 个字母或数字（.sh、.yaml、.md）。
var titleExtPattern = regexp.MustCompile(`^\.[A-Za-z0-9]{1,6}$`)

// CleanRelativePath 检查并整理文件夹上传时浏览器给的相对路径（webkitRelativePath，例如 运维资料/应急预案/主库切换.docx）。
// 和压缩包一样拒绝 ../、绝对路径；不安全时返回空，按单个文件处理（只用文件名）。
func CleanRelativePath(rel string) string {
	rel = strings.Trim(strings.ReplaceAll(strings.TrimSpace(rel), `\`, "/"), "/")
	if rel == "" || strings.Contains(rel, "..") || strings.Contains(rel, ":") {
		return ""
	}
	clean := path.Clean(rel)
	if clean != rel {
		return ""
	}
	return clean
}

// commonTopDir 返回所有路径共用的最外层目录（带结尾的“/”），没有时返回空。
// 上传整个文件夹或项目目录打的 zip 时，里面的文件一般都在同一个最外层目录下（项目/docs/a.md），
// 这一层不建成知识库目录：项目的根目录就对应上传到的那个知识库目录。
// 只要有一个文件直接放在最外层（没有目录），或者最外层不止一个目录，就原样保留。
func commonTopDir(names []string) string {
	top := ""
	for _, name := range names {
		first, _, ok := strings.Cut(name, "/")
		if !ok || first == "" || (top != "" && top != first) {
			return ""
		}
		top = first
	}
	if top == "" {
		return ""
	}
	return top + "/"
}

// archiveExts 是压缩包和软件包的扩展名：压缩包里再套的这些文件不解开、不导入。
var archiveExts = []string{".zip", ".jar", ".war", ".ear", ".apk", ".tar", ".gz", ".tgz", ".bz2", ".xz", ".7z", ".rar",
	".rpm", ".deb", ".whl", ".nupkg", ".iso", ".msi", ".exe", ".dmg"}

// archiveExt 判断文件名是不是压缩包或软件包。
func archiveExt(name string) bool {
	lower := strings.ToLower(name)
	for _, ext := range archiveExts {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// importable 判断压缩包里的一个文件要不要处理：隐藏文件和隐藏目录里的文件（.git/、.idea/、.DS_Store）、
// 系统自动加的文件（__MACOSX、Thumbs.db）不处理，也不提示。项目目录打的包里常有这些。
func importable(name string) bool {
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") || part == "__MACOSX" {
			return false
		}
	}
	return path.Base(name) != "Thumbs.db"
}

// SkippedFile 是压缩包里没有导入的文件和原因。
type SkippedFile struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// WalkZip 逐个解开压缩包里的文件交给 fn（一次只有一个文件在内存里）。Name 带压缩包里的相对目录，
// 所有文件共用的最外层目录去掉（见 commonTopDir）。
// 拒绝 ../ 这类越界路径；明显不支持的类型直接跳过；超过数量或大小限制时整个包拒绝。
func WalkZip(r io.ReaderAt, size int64, fn func(UploadedFile)) ([]SkippedFile, error) {
	if size > MaxZipBytes {
		return nil, fmt.Errorf("压缩包超过 %dMB", MaxZipBytes>>20)
	}
	reader, err := zip.NewReader(r, size)
	if err != nil {
		return nil, errors.New("不是有效的 zip 压缩包")
	}
	if len(reader.File) > MaxZipFiles {
		return nil, fmt.Errorf("压缩包里的文件超过 %d 个", MaxZipFiles)
	}
	var declared uint64
	for _, f := range reader.File {
		declared += f.UncompressedSize64
	}
	if declared > maxZipUncompressed {
		return nil, fmt.Errorf("压缩包解压后超过 %dMB", maxZipUncompressed>>20)
	}

	// 先看一遍目录：所有文件是不是都在同一个最外层目录下。
	var names []string
	for _, f := range reader.File {
		if name := zipEntryName(f); !f.FileInfo().IsDir() && importable(name) {
			names = append(names, name)
		}
	}
	top := commonTopDir(names)

	var skipped []SkippedFile
	var total int64
	for _, f := range reader.File {
		if f.FileInfo().IsDir() {
			continue
		}
		name := zipEntryName(f)
		clean := path.Clean("/" + name)[1:]
		if clean == "" || clean != name || strings.HasPrefix(name, "/") || strings.Contains(name, "..") {
			skipped = append(skipped, SkippedFile{Name: name, Reason: "路径不安全，已跳过"})
			continue
		}
		if !importable(name) {
			continue // 隐藏文件、系统自动加的文件，不提示
		}
		if archiveExt(name) {
			// 项目目录里常带着软件包、安装包，它们不是文档：不再解开，也不导入
			skipped = append(skipped, SkippedFile{Name: name, Reason: "压缩包里的压缩包、软件包不再解开，没有导入"})
			continue
		}
		if _, err := docparse.Detect(name, []byte("x")); err != nil {
			var mismatch *docparse.MismatchError
			// 图片交给真正解析时判断（配置了图片理解模型才收）
			if !errors.As(err, &mismatch) && !errors.Is(err, docparse.ErrImage) {
				skipped = append(skipped, SkippedFile{Name: name, Reason: err.Error()})
				continue
			}
		}
		if f.UncompressedSize64 > MaxFileBytes {
			skipped = append(skipped, SkippedFile{Name: name, Reason: fmt.Sprintf("超过 %dMB", MaxFileBytes>>20)})
			continue
		}
		rc, err := f.Open()
		if err != nil {
			skipped = append(skipped, SkippedFile{Name: name, Reason: "读取失败"})
			continue
		}
		// 多读 1 个字节：声明的大小和实际不符（被篡改的压缩包）时也能发现。
		body, err := io.ReadAll(io.LimitReader(rc, MaxFileBytes+1))
		rc.Close()
		if err != nil || len(body) > MaxFileBytes {
			skipped = append(skipped, SkippedFile{Name: name, Reason: "读取失败或超过大小限制"})
			continue
		}
		if total += int64(len(body)); total > maxZipUncompressed {
			return skipped, fmt.Errorf("压缩包解压后超过 %dMB", maxZipUncompressed>>20)
		}
		fn(UploadedFile{Name: strings.TrimPrefix(name, top), Data: body})
	}
	return skipped, nil
}

// zipEntryName 返回压缩包里的文件名。Windows 自带的压缩工具常用 GBK 存中文文件名：
// 名字不是合法的 UTF-8 时按 GB18030 解码。（不看 NonUTF8 标记：很多工具存的是 UTF-8 却没打标记。）
func zipEntryName(f *zip.File) string {
	name := strings.ReplaceAll(f.Name, `\`, "/")
	if !utf8.ValidString(name) {
		if decoded, err := simplifiedchinese.GB18030.NewDecoder().String(name); err == nil {
			return decoded
		}
	}
	return name
}
