package kbapi

import "time"

// Folder 是知识库目录树上的一个目录。
type Folder struct {
	ID          uint   `json:"id"`
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"` // 目录所在的库：环境 ID，为空表示项目通用库
	ParentID    *uint  `json:"parent_id"`
	Name        string `json:"name"`
	// SyncSourceID 不为空表示这个目录从 Git 同步，里面的文档是只读副本。
	SyncSourceID *uint     `json:"sync_source_id,omitempty"`
	CreatedBy    string    `json:"created_by"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Library 返回目录所在的库。
func (f Folder) Library() Library { return Library{ProjectID: f.ProjectID, Environment: f.Environment} }

// Document 是一篇文档的属性（不含正文，正文在版本里）。
type Document struct {
	ID             uint       `json:"id"`
	ProjectID      string     `json:"project_id"`
	FolderID       *uint      `json:"folder_id"`
	Title          string     `json:"title"`
	Environment    string     `json:"environment"` // 文档所在的库：环境 ID，为空表示项目通用库
	Services       []string   `json:"services"`
	Owner          string     `json:"owner"`
	ReviewDays     int        `json:"review_days"`
	LastVerifiedAt *time.Time `json:"last_verified_at"`
	Status         string     `json:"status"`
	Origin         string     `json:"origin"`
	OriginRef      string     `json:"origin_ref"`
	CreatedBy      string     `json:"created_by"`
	UpdatedBy      string     `json:"updated_by"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// Library 返回文档所在的库。
func (d Document) Library() Library {
	return Library{ProjectID: d.ProjectID, Environment: d.Environment}
}

// SensitiveCount 是一个版本里检测到的某类敏感信息的数量（不记原文）。
type SensitiveCount struct {
	Kind   string `json:"kind"`
	Count  int    `json:"count"`
	Masked bool   `json:"masked"`
}

// Version 是文档的一个版本。列表里不带正文（Content 为空）。
type Version struct {
	ID         uint             `json:"id"`
	DocumentID uint             `json:"document_id"`
	VersionNo  int              `json:"version_no"`
	Content    string           `json:"content,omitempty"`
	SourceName string           `json:"source_name"` // 上传时的文件名
	FileKind   string           `json:"file_kind"`
	Format     string           `json:"format"` // markdown / code
	Language   string           `json:"language"`
	Note       string           `json:"note"` // 这一版改了什么
	Sensitive  []SensitiveCount `json:"sensitive"`
	CreatedBy  string           `json:"created_by"`
	CreatedAt  time.Time        `json:"created_at"`
}

// DocumentSummary 是文档列表里的一行。
type DocumentSummary struct {
	Document
	CurrentVersionNo int    `json:"current_version_no"`
	Outdated         bool   `json:"outdated"` // 超过核实周期没有核实（“可能过期”）
	FileName         string `json:"file_name"`
	DisplayName      string `json:"display_name"`
}

// DocumentView 是打开一篇文档时看到的内容。
type DocumentView struct {
	DocumentSummary
	FolderPath []string `json:"folder_path"`
	Path       string   `json:"path"`    // 文档在知识库里的路径，以知识库为根
	Version    *Version `json:"version"` // 显示的版本（含正文）
}

// SaveResult 是新建或保存文档的结果。
type SaveResult struct {
	Document  Document         `json:"document"`
	Version   *Version         `json:"version,omitempty"` // 内容没变时为空
	Unchanged bool             `json:"unchanged"`
	Sensitive []SensitiveCount `json:"sensitive"`
}

// DocumentInput 是新建文档时填写的信息（经 POST /api/v1/knowledge/integration/documents 发给知识库平台）。
type DocumentInput struct {
	ProjectID   string
	Environment string // 放进哪个库：环境 ID 是那个环境的环境库，空是项目通用库
	FolderID    *uint  // 库里的目录，空表示库的根目录
	Title       string
	Content     string
	Services    []string
	Owner       string
	ReviewDays  int
	Note        string // 这一版改了什么
	Origin      string // OriginDevWork / OriginIncident
	OriginRef   string
	Draft       bool   // 草稿不会被检索到，审核发布后才进知识库
	Sensitive   string // SensitiveAsk / SensitiveMask / SensitiveKeep
	By          string // Agent 这边的操作人（经 X-Operator 记进知识库平台的版本和操作日志）
}

// ContentInput 是给已有文档保存新正文时填写的信息。
type ContentInput struct {
	Content   string
	Note      string
	Sensitive string
	By        string
}

// ListFilter 是文档列表的筛选条件。
type ListFilter struct {
	Library // 只列这个库里的文档
	// InFolder 为 true 时只列 FolderID 这个目录下的文档（FolderID 为空表示库的根目录）；为 false 时列整个库。
	InFolder     bool
	FolderID     *uint
	Query        string // 按标题模糊匹配
	Status       string // draft / published，空表示都要
	OnlyOutdated bool
}
