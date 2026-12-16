package kbapi

// 下面是 Agent 发给知识库平台的写入请求（/api/v1/knowledge/integration/…，令牌角色要“运维”）。

// CreateDocumentRequest 是 POST /api/v1/knowledge/integration/documents 的请求。
type CreateDocumentRequest struct {
	ProjectID   string   `json:"project_id"`
	Environment string   `json:"environment"` // 空是项目通用库
	FolderID    *uint    `json:"folder_id"`
	Title       string   `json:"title"`
	Content     string   `json:"content"`
	Services    []string `json:"services,omitempty"`
	Owner       string   `json:"owner,omitempty"`
	ReviewDays  int      `json:"review_days,omitempty"`
	Note        string   `json:"note,omitempty"`
	Origin      string   `json:"origin,omitempty"`
	OriginRef   string   `json:"origin_ref,omitempty"`
	Draft       bool     `json:"draft,omitempty"`
	Sensitive   string   `json:"sensitive,omitempty"`
}

// SaveContentRequest 是 PUT /api/v1/knowledge/integration/documents/:id/content 的请求。
type SaveContentRequest struct {
	Content   string `json:"content"`
	Note      string `json:"note"`
	Sensitive string `json:"sensitive"`
}

// CreateFolderRequest 是 POST /api/v1/knowledge/integration/folders 的请求。
type CreateFolderRequest struct {
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	ParentID    *uint  `json:"parent_id"`
	Name        string `json:"name"`
}

// RenameFolderRequest 是 PATCH /api/v1/knowledge/integration/folders/:id 的请求。
type RenameFolderRequest struct {
	Name string `json:"name"`
}

// IncidentDraftRequest 是 POST /api/v1/knowledge/integration/incident-drafts 的请求：故障解决时写复盘草稿。
type IncidentDraftRequest struct {
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	Title       string `json:"title"`
	Content     string `json:"content"`
	OriginRef   string `json:"origin_ref"` // 故障编号
}

// IncidentDraftResponse 是复盘草稿接口的回答。
type IncidentDraftResponse struct {
	DocumentID uint `json:"document_id"`
}

// ErrorResponse 是知识库平台出错时的回答。
type ErrorResponse struct {
	Error string `json:"error"`
}
