// Package kbmcp 把 SimpleOps 知识库平台的检索做成 MCP 服务（Streamable HTTP，挂在 /mcp）。
//
// 工具沿用 MCP 上检索类服务的事实约定（OpenAI 定的 search + fetch），别的 Agent、工具不用懂 SimpleOps 也能用：
//
//	search(query)  → {results: [{id, title, url, text, metadata}]}
//	fetch(id)      → {id, title, text, url, metadata}
//
// SimpleOps 自己需要的信息（版本、行号、原件位置、所在的库、可能过期……）全放在 metadata 里（扩展层），
// 只认标准字段的调用方忽略它即可。SimpleOps Agent 接自家知识库也走这个接口，不开后门。
//
// 本文件是调用双方共用的数据结构（Agent 解析检索结果时也用它）。
package kbmcp

import (
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/rag"
)

// 工具名。
const (
	ToolSearch = "search"
	ToolFetch  = "fetch"
)

// SearchInput 是 search 的参数。
type SearchInput struct {
	Query string `json:"query" jsonschema:"检索词或问题，例如：磁盘满了怎么处理、OOMKilled"`
	// Project 和 Environment 决定查哪几个库：环境的环境库 + 项目通用库。
	Project     string `json:"project,omitempty" jsonschema:"项目 ID。知识库平台只有一个项目时可以不填"`
	Environment string `json:"environment,omitempty" jsonschema:"环境 ID，例如 dev、prd。不填时只查项目通用库"`
	Service     string `json:"service,omitempty" jsonschema:"可选，只看适用于某个服务的文档"`
	TopK        int    `json:"top_k,omitempty" jsonschema:"最多返回几段，默认按知识库设置，最大 20"`
	// Mode 是 SimpleOps 扩展：keyword（只用关键词，不调用模型，很快）/ vector / hybrid / hybrid_rerank，空是默认。
	Mode string `json:"mode,omitempty" jsonschema:"可选：keyword、vector、hybrid、hybrid_rerank，不填用默认方式"`
}

// SearchOutput 是 search 的结果。
type SearchOutput struct {
	Results []SearchResult `json:"results"`
	// Mode 和 Notes 是 SimpleOps 扩展：实际用的检索方式、给人看的说明（例如没配向量模型只用了关键词）。
	Mode  string   `json:"mode,omitempty"`
	Notes []string `json:"notes,omitempty"`
}

// SearchResult 是一个命中的片段。
type SearchResult struct {
	ID    string `json:"id"` // 文档编号，fetch 用它取全文
	Title string `json:"title"`
	URL   string `json:"url"` // 知识库平台上打开这篇文档、跳到这一段的地址
	Text  string `json:"text"`
	// Metadata 是 SimpleOps 扩展信息。
	Metadata HitMeta `json:"metadata"`
}

// HitMeta 是命中片段的扩展信息：检索结果的全部字段（正文在 Text 里，这里不重复）加上项目和库名。
type HitMeta struct {
	rag.Hit
	Project string `json:"project"`
	Library string `json:"library"` // “dev 环境库”或“通用库”
}

// FetchInput 是 fetch 的参数。
type FetchInput struct {
	ID string `json:"id" jsonschema:"search 结果里的 id（文档编号）"`
}

// FetchOutput 是一篇文档当前版本的全文。
type FetchOutput struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Text     string   `json:"text"`
	URL      string   `json:"url"`
	Metadata DocMeta  `json:"metadata"`
	Warnings []string `json:"warnings,omitempty"`
}

// DocMeta 是文档的扩展信息。
type DocMeta struct {
	DocumentID     uint       `json:"document_id"`
	VersionNo      int        `json:"version_no"`
	Project        string     `json:"project"`
	Environment    string     `json:"environment"`
	Library        string     `json:"library"`
	Path           string     `json:"path"`
	FileName       string     `json:"file_name,omitempty"`
	FileKind       string     `json:"file_kind,omitempty"`
	Format         string     `json:"format,omitempty"`
	Language       string     `json:"language,omitempty"`
	Owner          string     `json:"owner,omitempty"`
	LastVerifiedAt *time.Time `json:"last_verified_at,omitempty"`
	Outdated       bool       `json:"outdated"`
	UpdatedAt      time.Time  `json:"updated_at"`
}
