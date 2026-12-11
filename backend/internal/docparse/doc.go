// Package docparse 把上传的文件变成“可检索的文字”：认出文件类型，再按类型解析成 Markdown 或原样的代码。
//
// 知识库上传和聊天附件共用这里（设计见 docs/design/15-知识库多格式与聊天附件.md）。
// 只做纯解析，不碰数据库，也不调模型；解析在 Agent 进程里完成，服务器上不需要另装软件。
//
// 支持的类型：
//
//	纯文字  .md .markdown .txt                → Markdown，原样
//	代码    .go .py .sh .yaml .json .conf 等  → 原样（Format = code，记下语言）；不认识扩展名的文本文件也按代码处理
//	表格    .csv .tsv                          → Markdown 表格，按“表头 + 一批行”分块
//	Word    .docx .docm                        → Markdown：标题层级、段落、列表、表格；宏不执行
//	Excel   .xlsx .xlsm                        → Markdown 表格：每个工作表一节，按“表头 + 一批行”分块
//	PPT     .pptx .pptm                        → Markdown：每张幻灯片一节，含表格和演讲者备注
//	PDF     .pdf                               → Markdown：按页，字号大的短行当标题；没有文字层的页靠图片理解
//	图片    .png .jpg .gif .webp .bmp .tif     → 图片理解模型识别出的文字（配置了图片理解模型才收，见 images.go）
//	draw.io .drawio .dio，导出的 .xml，带图数据的 .drawio.png / .drawio.svg → 每页的节点、连线、文字（见 drawio.go）
//	Visio   .vsdx .vsdm                        → 同上（见 visio.go）；不经过图片模型
//
// 文件里嵌着的图片（Word、PPT、Excel、PDF）在原位置编号“图 N”，识别出的文字放回原位置，见 images.go。
//
// 解析结果里用“位置标记”记下每一块在原件里的位置（第几页、第几张幻灯片、哪个单元格范围），
// 见 locator.go。切块时按标记切开，引用时就能定位到原件里的位置。
package docparse

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"
)

// 文件类型。
const (
	KindMarkdown = "markdown" // .md .markdown .txt
	KindCode     = "code"     // 代码、脚本、配置文件、日志
	KindCSV      = "csv"      // .csv .tsv
	KindDocx     = "docx"     // Word
	KindXlsx     = "xlsx"     // Excel
	KindPptx     = "pptx"     // PowerPoint
	KindPDF      = "pdf"      // PDF
	KindImage    = "image"    // 单独的一张图片（交给图片理解模型，docs/design/18）
	KindDrawio   = "drawio"   // draw.io 图（docs/design/20）
	KindVisio    = "visio"    // Visio 图（docs/design/20）
)

// 解析结果的显示格式。
const (
	FormatMarkdown = "markdown" // 按 Markdown 显示
	FormatCode     = "code"     // 按代码显示（带行号），Content 就是文件原文
)

// Result 是解析结果。
type Result struct {
	Kind     string // 文件类型（上面的 Kind 常量）
	Format   string // Content 的显示格式
	Language string // Format 为 code 时的语言（go、python、bash、yaml……），不认识时为空
	MIME     string // 原件的 MIME 类型（下载、预览时用）
	// Content 是可检索的文字：Markdown（可能带位置标记）或代码原文。
	Content string
	// Images 是文件里嵌着的图片数量（出现几次算几张，包括图标）。
	Images int
	// ImageRefs 是送去（或已经）识别的图片，去重后按出现顺序；没配置图片理解模型时为空。
	ImageRefs []ImageRef
	// ImagesPending 是 ImageRefs 里还没有识别结果的张数。
	ImagesPending int
	// Warnings 是解析时的提示，例如“只导入了前 20000 行”。
	Warnings []string
}

// Limits 是解析的限制，防止一个文件把内存吃光。
type Limits struct {
	MaxContentBytes int // 解析出的文字最多多少字节，超出的部分截掉并提示
	MaxSheetRows    int // Excel / CSV 每个工作表最多读多少行
	MaxPDFPages     int // PDF 最多读多少页
	MaxUnzipBytes   int64
	// Images 是对图片的处理方式（没配置图片理解模型时用零值：图片只留占位）。
	Images ImageOptions
}

// DefaultLimits 是默认限制。
var DefaultLimits = Limits{
	MaxContentBytes: 5 << 20,
	MaxSheetRows:    20000,
	MaxPDFPages:     1000,
	MaxUnzipBytes:   500 << 20,
}

func (l Limits) withDefaults() Limits {
	if l.MaxContentBytes <= 0 {
		l.MaxContentBytes = DefaultLimits.MaxContentBytes
	}
	if l.MaxSheetRows <= 0 {
		l.MaxSheetRows = DefaultLimits.MaxSheetRows
	}
	if l.MaxPDFPages <= 0 {
		l.MaxPDFPages = DefaultLimits.MaxPDFPages
	}
	if l.MaxUnzipBytes <= 0 {
		l.MaxUnzipBytes = DefaultLimits.MaxUnzipBytes
	}
	return l
}

// 不能解析的原因。页面直接把 Error() 显示给用户，所以都写成用户看得懂的话。
var (
	ErrLegacyOffice = errors.New("旧版 Office 格式（.doc / .xls / .ppt）不支持，请用 Office 或 WPS 另存为 .docx / .xlsx / .pptx 后再上传")
	ErrImage        = errors.New("图片要先在“设定 › 模型”里配置图片理解模型，才能识别里面的内容")
	ErrImageFormat  = errors.New("这种图片格式（SVG、HEIC、ICO 等）不支持，请转成 PNG 或 JPG 后再上传")
	ErrNoTextLayer  = errors.New("这个 PDF 没有文字层（可能是扫描件），要先在“设定 › 模型”里配置图片理解模型才能识别")
	ErrEncrypted    = errors.New("文件加了密码，请去掉密码后再上传")
	ErrBinary       = errors.New("不支持的文件类型（不是文本文件，也不是 Word / Excel / PPT / PDF）")
	ErrEmpty        = errors.New("文件里没有可以导入的文字")
)

// MismatchError 表示扩展名和文件内容对不上（例如把 exe 改名成 .docx）。
type MismatchError struct {
	Name   string
	Actual string // 按内容判断出的类型
}

func (e *MismatchError) Error() string {
	return fmt.Sprintf("%s 的扩展名和内容对不上（内容看起来是 %s），已拒绝", e.Name, e.Actual)
}

// Parse 认出文件类型并解析。name 是文件名（用来看扩展名、猜语言），data 是文件内容。
func Parse(name string, data []byte, limits Limits) (*Result, error) {
	limits = limits.withDefaults()
	if IsImage(name, data) { // 带 draw.io 图数据的 PNG / SVG 不算图片，按图读（见 IsImage）
		return parseStandaloneImage(name, data, limits)
	}
	kind, err := Detect(name, data)
	if err != nil {
		return nil, err
	}
	imgs := newImageCollector(limits.Images)
	var res *Result
	switch kind {
	case KindDocx:
		res, err = parseDocx(data, limits, imgs)
	case KindXlsx:
		res, err = parseXlsx(data, limits, imgs)
	case KindPptx:
		res, err = parsePptx(data, limits, imgs)
	case KindPDF:
		res, err = parsePDF(data, limits, imgs)
	case KindDrawio:
		res, err = parseDrawio(data, limits)
	case KindVisio:
		res, err = parseVisio(data, limits)
	default:
		res, err = parseText(name, kind, data, limits)
	}
	if err != nil {
		return nil, err
	}
	res.Content = imgs.fill(res.Content)
	imgs.finish(res)
	res.Kind = kind
	if res.MIME == "" {
		res.MIME = mimeOf(kind)
	}
	if strings.TrimSpace(res.Content) == "" {
		return nil, ErrEmpty
	}
	res.Content = truncateContent(res, limits.MaxContentBytes)
	return res, nil
}

// parseStandaloneImage 解析单独上传的一张图片：没配置图片理解模型时拒绝（和第一期一样跳过）。
func parseStandaloneImage(name string, data []byte, limits Limits) (*Result, error) {
	if !imageExtFormats[strings.ToLower(path.Ext(name))] && !isImage(data) {
		return nil, ErrImageFormat
	}
	if !limits.Images.Enabled {
		return nil, ErrImage
	}
	if !isImage(data) {
		return nil, &MismatchError{Name: name, Actual: "不是图片"}
	}
	res, err := parseImage(name, data, limits.Images)
	if err != nil {
		return nil, err
	}
	res.Kind = KindImage
	res.Content = truncateContent(res, limits.MaxContentBytes)
	return res, nil
}

// IsImage 判断是不是要交给图片理解模型的图片文件（按扩展名或内容）。
// draw.io 导出时勾了“包含图表副本”的 PNG / SVG 里带着完整的图数据，直接按图读更准，不算图片。
func IsImage(name string, data []byte) bool {
	if !imageExts[strings.ToLower(path.Ext(name))] && !isImage(data) {
		return false
	}
	_, diagram := embeddedDrawio(data)
	return !diagram
}

// truncateContent 把超长的文字在行尾截断，并加一条提示。
func truncateContent(res *Result, max int) string {
	content := res.Content
	if len(content) <= max {
		return content
	}
	cut := strings.LastIndexByte(content[:max], '\n')
	if cut <= 0 {
		cut = max
		for cut > 0 && !utf8.RuneStart(content[cut]) {
			cut--
		}
	}
	res.Warnings = append(res.Warnings, fmt.Sprintf("文字太长，只导入了前 %dMB", max>>20))
	return content[:cut]
}

// mimeOf 返回原件的 MIME 类型。
func mimeOf(kind string) string {
	switch kind {
	case KindDocx:
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case KindXlsx:
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case KindPptx:
		return "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	case KindPDF:
		return "application/pdf"
	case KindCSV:
		return "text/csv; charset=utf-8"
	case KindDrawio:
		return "application/vnd.jgraph.mxfile"
	case KindVisio:
		return "application/vnd.ms-visio.drawing.main+xml"
	case KindMarkdown:
		return "text/markdown; charset=utf-8"
	default:
		return "text/plain; charset=utf-8"
	}
}

// IsBinaryKind 判断这种类型的原件是不是二进制文件（需要专门的预览，编辑正文不会改动原件）。
func IsBinaryKind(kind string) bool {
	switch kind {
	case KindDocx, KindXlsx, KindPptx, KindPDF, KindImage, KindDrawio, KindVisio:
		return true
	}
	return false
}
