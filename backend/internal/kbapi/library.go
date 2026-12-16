package kbapi

import (
	"errors"
	"path"
	"regexp"
	"strings"
)

// Library 是知识库平台上的一个库：每个环境一个环境库（只有这个环境查得到），每个项目一个通用库（项目的所有环境都查得到）。
type Library struct {
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"` // 为空表示项目通用库
}

// Common 表示是项目通用库。
func (l Library) Common() bool { return l.Environment == "" }

// LibraryLabel 是给人看的库名：环境库是“dev 环境库”，通用库是“通用库”（和知识库平台的叫法一样）。
func LibraryLabel(environment string) string {
	if environment == "" {
		return "通用库"
	}
	return environment + " 环境库"
}

// KBPath 是文档在知识库里的路径，以知识库为根：KBPath(["运维手册", "数据库"], "主库切换.docx") = "/运维手册/数据库/主库切换.docx"。
func KBPath(folders []string, name string) string {
	return "/" + strings.Join(append(append([]string{}, folders...), name), "/")
}

// DisplayName 是列表、来源里显示的名字：标题带上原件的扩展名（值班手册 → 值班手册.docx），一眼能看出是 Word、Excel 还是 PDF。
// 标题已经带扩展名时就是标题本身；没有原件的文档（在页面上新建的、故障复盘草稿）正文是 Markdown，按 .md 显示。
// 和知识库平台的算法一样，来源卡片和平台页面上的名字对得上。
func DisplayName(title, sourceName string) string {
	ext := path.Ext(fileName(sourceName))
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

// fileName 去掉上传时带的目录（文件夹上传、压缩包里的相对路径）。
func fileName(sourceName string) string {
	name := strings.TrimSpace(strings.ReplaceAll(sourceName, `\`, "/"))
	if name == "" {
		return ""
	}
	return path.Base(name)
}

// 文档状态和来源（知识库平台的取值）。
const (
	StatusDraft     = "draft"     // 草稿（例如故障复盘，待审核），不会被检索到
	StatusPublished = "published" // 已发布

	OriginDevWork  = "devwork"  // 开发助手定稿发布的开发资料
	OriginIncident = "incident" // 已解决故障生成的复盘草稿
)

// 发现敏感信息时怎么办（写文档时的 sensitive 字段）。
const (
	SensitiveAsk  = ""     // 发现了就报错，让人决定
	SensitiveMask = "mask" // 打码后保存
	SensitiveKeep = "keep" // 仍然保存原文
)

// 知识库平台按错误原文回答（{"error": "…"}），Agent 认回这几种（见 knowledge.mapError），开发助手按种类处理（例如同名时换个名字）。
// 原文和知识库平台一致，contract/knowledge-api.json 的 error_messages 核对。
var (
	ErrNameTaken        = errors.New("同一个目录下已经有这个名字")
	ErrFolderNotFound   = errors.New("目录不存在")
	ErrDocumentNotFound = errors.New("文档不存在")
	ErrVersionNotFound  = errors.New("版本不存在")
	ErrNoFile           = errors.New("这一版没有原件（是在页面上编写的文字）")
)

// KnownErrors 是 Agent 认得的全部错误。
var KnownErrors = []error{ErrNameTaken, ErrFolderNotFound, ErrDocumentNotFound, ErrVersionNotFound, ErrNoFile}
