package kbapi

import "time"

// 知识库平台的 MCP 服务（Streamable HTTP，挂在 /mcp）有两个工具，沿用 MCP 上检索类服务的事实约定（search + fetch）。
// SimpleOps 自己需要的信息（版本、行号、原件位置、所在的库、可能过期……）放在 metadata 里。
const (
	ToolSearch = "search"
	ToolFetch  = "fetch"
)

// SearchInput 是 search 的参数。
type SearchInput struct {
	Query       string `json:"query"`
	Project     string `json:"project,omitempty"`     // 知识库平台的项目 ID
	Environment string `json:"environment,omitempty"` // 环境库；不填时只查项目通用库
	Service     string `json:"service,omitempty"`     // 只看适用于某个服务的文档
	TopK        int    `json:"top_k,omitempty"`
	Mode        string `json:"mode,omitempty"` // keyword / vector / hybrid / hybrid_rerank，空是平台的默认方式
}

// SearchOutput 是 search 的结果。
type SearchOutput struct {
	Results []SearchResult `json:"results"`
	Mode    string         `json:"mode,omitempty"`  // 实际用的检索方式
	Notes   []string       `json:"notes,omitempty"` // 给人看的说明（例如没配向量模型只用了关键词）
}

// SearchResult 是一个命中的片段。
type SearchResult struct {
	ID       string  `json:"id"` // 文档编号，fetch 用它取全文
	Title    string  `json:"title"`
	URL      string  `json:"url"` // 知识库平台上打开这篇文档、跳到这一段的地址
	Text     string  `json:"text"`
	Metadata HitMeta `json:"metadata"`
}

// Hit 是命中片段在知识库平台里的位置和属性。
type Hit struct {
	ChunkID    uint   `json:"chunk_id"`
	DocumentID uint   `json:"document_id"`
	VersionID  uint   `json:"version_id"`
	VersionNo  int    `json:"version_no"`
	Seq        int    `json:"seq"`
	Title      string `json:"title"`
	Heading    string `json:"heading"`
	// Content 在 MCP 结果里为空（正文在 SearchResult.Text），测试里的假知识库会填。
	Content   string `json:"content"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Locator   string `json:"locator,omitempty"` // 原件里的位置：page=3、slide=7、sheet="容量表" range="A2:E51"……
	Format    string `json:"format,omitempty"`  // markdown / code
	Language  string `json:"language,omitempty"`
	FileKind  string `json:"file_kind,omitempty"`
	FileName  string `json:"file_name,omitempty"` // 原件的文件名（带扩展名），在页面上新建的文档为空
	Path      string `json:"path"`                // 文档在知识库里的路径，以知识库为根
	// Environment 是片段所在的库：环境 ID 是那个环境的环境库，空是项目通用库。
	Environment    string     `json:"environment"`
	Score          float64    `json:"score"`
	MatchedBy      []string   `json:"matched_by"` // keyword / vector / rerank
	Owner          string     `json:"owner"`
	LastVerifiedAt *time.Time `json:"last_verified_at"`
	Outdated       bool       `json:"outdated"` // 超过核实周期没有核实（“可能过期”）
}

// HitMeta 是命中片段的扩展信息：Hit 的全部字段加上项目和库名。
type HitMeta struct {
	Hit
	Project string `json:"project"`
	Library string `json:"library"` // “dev 环境库”或“通用库”
}

// FetchInput 是 fetch 的参数。
type FetchInput struct {
	ID string `json:"id"`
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

// DocMeta 是 fetch 结果里文档的扩展信息。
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
