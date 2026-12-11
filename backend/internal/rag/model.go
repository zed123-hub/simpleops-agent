// Package rag 是 RAG 知识库：文档的目录、版本、切块、索引和检索都在这里。
//
// 设计见 docs/design/12-RAG知识库与数据库设计.md 第 3、4 节。一份文档的生命周期：
//
//	导入或在线编辑（documents.go、importer.go）
//	  → 检测敏感信息（sensitive.go）→ 新建版本、切块、算关键词（chunker.go、tokenize.go）
//	  → 后台给新片段算向量（indexer.go，用 embedding.go 调向量模型）
//	  → 一个事务里把“当前版本”换成新版本
//	提问时（search.go）：关键词 + 向量两路检索 → 融合排序 → 重排（rerank.go，可选）→ 前几段
//
// Agent 只通过 Searcher 接口检索，不直接查这里的表；以后要把知识库拆成独立服务，
// 换一个走 HTTP 的 Searcher 实现即可。
package rag

import (
	"time"
)

// 文档状态。
const (
	StatusDraft     = "draft"     // 草稿（例如故障复盘，待审核），不会被检索到
	StatusPublished = "published" // 已发布
)

// 文档来源。
const (
	OriginUpload   = "upload"   // 上传的文件
	OriginEditor   = "editor"   // 在页面上新建
	OriginIncident = "incident" // 已解决故障生成的复盘草稿
	OriginGit      = "git"      // 从 Git 仓库同步来的（docs/design/26）：OriginRef 是“来源 ID:仓库路径”
)

// 索引状态。
const (
	IndexOK       = "ok"       // 当前版本已经可以检索（关键词 + 向量）
	IndexPending  = "indexing" // 新版本正在算向量，检索的仍是旧版本
	IndexKeywords = "partial"  // 向量没算成（模型没配置或调用失败），这一版只能按关键词检索
)

// 图片理解状态（文档里的图片在后台一张一张识别，见 images.go）。
const (
	ImageNone    = ""        // 没有要识别的图片
	ImagePending = "pending" // 排队中
	ImageRunning = "running" // 识别中
	ImageDone    = "done"    // 识别完了
	ImageFailed  = "failed"  // 出错（可以点“重新解析”再试）
)

// Library 是知识库里的一个“库”（见 docs/design/19-知识库按环境切割.md）：
// 每个环境一个环境库，只有这个环境查得到；每个项目一个通用库，项目的所有环境都查得到。
// 每篇文档、每个目录只属于一个库，每个库有自己的目录树和回收站。
type Library struct {
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"` // 为空表示项目通用库
}

// Common 表示是项目通用库。
func (l Library) Common() bool { return l.Environment == "" }

// LibraryLabel 是给人看的库名：环境库是“dev 环境库”，通用库是“通用库”。
func LibraryLabel(environment string) string {
	if environment == "" {
		return "通用库"
	}
	return environment + " 环境库"
}

// Folder 是目录树上的一个目录。
type Folder struct {
	ID        uint   `gorm:"primaryKey" json:"id"`
	ProjectID string `json:"project_id"`
	// Environment 是目录所在的库：环境 ID，为空表示项目通用库。目录和它的子目录、文档总在同一个库里。
	Environment string `json:"environment"`
	ParentID    *uint  `json:"parent_id"`
	Name        string `json:"name"`
	// SyncSourceID 不为空表示这个文件夹从 Git 同步（绑定的文件夹和同步时建出的子文件夹都记）：
	// 里面的文档是仓库的只读副本，页面上不能手动上传、改正文、移动或删除（见 SyncedFolder）。
	SyncSourceID *uint      `json:"sync_source_id,omitempty"`
	CreatedBy    string     `json:"created_by"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	DeletedAt    *time.Time `json:"deleted_at,omitempty"`
}

// TableName 指定表名（表结构见 storage/migrations/0003_knowledge.sql、0013_kb_libraries.sql、0020_kb_git_sync.sql）。
func (Folder) TableName() string { return "kb_folders" }

// Library 返回目录所在的库。
func (f Folder) Library() Library { return Library{ProjectID: f.ProjectID, Environment: f.Environment} }

// Document 是一篇文档（不含正文，正文在版本里）。
type Document struct {
	ID        uint   `gorm:"primaryKey" json:"id"`
	ProjectID string `json:"project_id"`
	FolderID  *uint  `json:"folder_id"`
	Title     string `json:"title"`
	// Environment 是文档所在的库：环境 ID（只有这个环境查得到），为空表示项目通用库（所有环境都查得到）。
	Environment string `json:"environment"`
	// Services 是适用服务，空表示不限。
	Services []string `gorm:"serializer:json" json:"services"`
	// Owner 是负责人。
	Owner string `json:"owner"`
	// ReviewDays 是核实周期（天），0 表示用知识库设置里的默认值。
	ReviewDays     int        `json:"review_days"`
	LastVerifiedAt *time.Time `json:"last_verified_at"`
	Status         string     `json:"status"`
	Origin         string     `json:"origin"`
	OriginRef      string     `json:"origin_ref"`
	// CurrentVersionID 是检索时用的版本；PendingVersionID 是正在建索引、还没生效的新版本。
	CurrentVersionID *uint  `json:"current_version_id"`
	PendingVersionID *uint  `json:"pending_version_id"`
	IndexStatus      string `json:"index_status"`
	IndexError       string `json:"index_error"`
	// 图片理解的进度（images.go）：ImageStatus 见 Image* 常量，ImageTotal / ImageDone 是这一版要识别几张、识别好了几张。
	ImageStatus string     `json:"image_status"`
	ImageTotal  int        `json:"image_total"`
	ImageDone   int        `json:"image_done"`
	ImageError  string     `json:"image_error"`
	CreatedBy   string     `json:"created_by"`
	UpdatedBy   string     `json:"updated_by"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	DeletedAt   *time.Time `json:"deleted_at,omitempty"`
	DeletedBy   string     `json:"deleted_by,omitempty"`
}

// TableName 指定表名。
func (Document) TableName() string { return "kb_documents" }

// Library 返回文档所在的库。
func (d Document) Library() Library {
	return Library{ProjectID: d.ProjectID, Environment: d.Environment}
}

// SensitiveCount 是一个版本里检测到的某类敏感信息的数量（不记原文）。
type SensitiveCount struct {
	Kind   string `json:"kind"`
	Count  int    `json:"count"`
	Masked bool   `json:"masked"` // 是否已打码
}

// Version 是文档的一个版本。
type Version struct {
	ID          uint   `gorm:"primaryKey" json:"id"`
	DocumentID  uint   `json:"document_id"`
	VersionNo   int    `json:"version_no"`
	Content     string `json:"content,omitempty"`
	ContentHash string `json:"content_hash"`
	// SourceName 是上传时的文件名（带扩展名；文件夹或压缩包里的文件带相对目录）。在线编辑保存的新版本沿用上一版的。
	SourceName string `json:"source_name"`
	// FileSHA256 是这一版对应的原件（filestore）；在页面上新建、编辑出来的纯文字版本为空。
	// Word / Excel / PPT / PDF 编辑正文后仍指向原来的原件。
	FileSHA256 *string `gorm:"column:file_sha256" json:"file_sha256,omitempty"`
	FileKind   string  `json:"file_kind"` // 原件类型（docparse 的 Kind），没有原件时为空
	FileSize   int64   `json:"file_size"`
	// Format 是正文的显示格式：markdown，或 code（代码原文，带行号显示）；Language 是代码的语言。
	Format   string `json:"format"`
	Language string `json:"language"`
	Note     string `json:"note"`
	// Parsed 表示正文是按原件解析出来的（上传、图片理解完成、重新解析），在线编辑过的为 false。
	Parsed     bool             `json:"parsed"`
	Sensitive  []SensitiveCount `gorm:"serializer:json" json:"sensitive"`
	ChunkCount int              `json:"chunk_count"`
	CreatedBy  string           `json:"created_by"`
	CreatedAt  time.Time        `json:"created_at"`
}

// TableName 指定表名。
func (Version) TableName() string { return "kb_versions" }

// Chunk 是版本切出来的一段，是检索和引用的最小单位。
type Chunk struct {
	ID          uint   `gorm:"primaryKey" json:"id"`
	VersionID   uint   `json:"version_id"`
	DocumentID  uint   `json:"document_id"`
	Seq         int    `json:"seq"`
	Heading     string `json:"heading"`
	Content     string `json:"content"`
	ContentHash string `json:"-"`
	StartLine   int    `json:"start_line"`
	EndLine     int    `json:"end_line"`
	// Locator 是在原件里的位置（page=3、slide=7、sheet="容量表" range="A2:E51"……，见 docparse.Locator），
	// 为空表示按行号定位。
	Locator string `json:"locator"`
	// SearchTokens 是 tsvector 的文字形式（tokenize.go 生成），只写不读。
	SearchTokens string `gorm:"column:search_tokens" json:"-"`
}

// TableName 指定表名。
func (Chunk) TableName() string { return "kb_chunks" }

// Generation 是一个索引代次：用哪个向量模型、多少维。
type Generation struct {
	ID           uint       `gorm:"primaryKey" json:"id"`
	Provider     string     `json:"provider"`
	BaseURL      string     `json:"base_url"`
	Model        string     `json:"model"`
	Dims         int        `json:"dims"`
	BatchSize    int        `json:"batch_size"`
	APIKeyCipher string     `json:"-"`
	Status       string     `json:"status"` // building / active / retired / failed
	Total        int        `json:"total"`
	Done         int        `json:"done"`
	Error        string     `json:"error"`
	CreatedBy    string     `json:"created_by"`
	CreatedAt    time.Time  `json:"created_at"`
	ActivatedAt  *time.Time `json:"activated_at"`
	RetiredAt    *time.Time `json:"retired_at"`
}

// TableName 指定表名。
func (Generation) TableName() string { return "kb_generations" }

// 索引代次状态。
const (
	GenBuilding = "building"
	GenActive   = "active"
	GenRetired  = "retired"
	GenFailed   = "failed"
)

// RerankSettings 是重排模型的设置（key 单独加密存）。
type RerankSettings struct {
	URL   string `json:"url"`
	Model string `json:"model"`
}

// RetrievalSettings 是检索参数。
type RetrievalSettings struct {
	TopK       int `json:"top_k"`       // 最终返回几段
	Candidates int `json:"candidates"`  // 每一路检索取多少候选
	ReviewDays int `json:"review_days"` // 文档默认核实周期（天）
	PurgeDays  int `json:"purge_days"`  // 回收站保留天数
}

// withDefaults 补上没填的检索参数。
func (r RetrievalSettings) withDefaults() RetrievalSettings {
	if r.TopK <= 0 {
		r.TopK = 5
	}
	if r.Candidates <= 0 {
		r.Candidates = 30
	}
	if r.ReviewDays <= 0 {
		r.ReviewDays = 180
	}
	if r.PurgeDays <= 0 {
		r.PurgeDays = 30
	}
	return r
}

// settingsRow 是 kb_settings 表的唯一一行。
type settingsRow struct {
	ID              int               `gorm:"primaryKey"`
	Rerank          RerankSettings    `gorm:"serializer:json"`
	RerankKeyCipher string            `gorm:"column:rerank_key_cipher"`
	Retrieval       RetrievalSettings `gorm:"serializer:json"`
	Vision          VisionSettings    `gorm:"serializer:json"`
	VisionKeyCipher string            `gorm:"column:vision_key_cipher"`
	UpdatedBy       string
	UpdatedAt       time.Time
}

func (settingsRow) TableName() string { return "kb_settings" }

// EvalCase 是检索评估的一个标准问题。
type EvalCase struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	ProjectID      string    `json:"project_id"`
	Environment    string    `json:"environment"`
	Question       string    `json:"question"`
	ExpectedDocIDs []uint    `gorm:"column:expected_doc_ids;serializer:json" json:"expected_doc_ids"`
	Note           string    `json:"note"`
	CreatedBy      string    `json:"created_by"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// TableName 指定表名。
func (EvalCase) TableName() string { return "kb_eval_cases" }
