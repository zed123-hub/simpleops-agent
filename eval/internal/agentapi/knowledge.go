package agentapi

import (
	"context"
	"net/url"
	"strconv"
	"time"
)

// 这个文件把评测专用的文档（E5、E6 用）导进知识库平台 SimpleOps Knowledge。它是另一个程序，
// 所以用的是另一个 Client：地址是平台的地址，令牌是平台发的“运维”角色接口令牌。
// project_id + environment 决定放进哪个环境的库。

// EnsureKnowledgeFolder 在环境库里找到或新建一个顶层目录，返回编号。
func (c *Client) EnsureKnowledgeFolder(ctx context.Context, project, env, name string) (uint, error) {
	id, err := c.FindKnowledgeFolder(ctx, project, env, name)
	if err != nil || id != 0 {
		return id, err
	}
	var created struct {
		ID uint `json:"id"`
	}
	err = c.do(ctx, "POST", "/api/v1/knowledge/folders", map[string]any{"project_id": project, "environment": env, "name": name}, &created)
	return created.ID, err
}

// FindKnowledgeFolder 在环境库里找顶层目录，找不到返回 0（不新建）。
func (c *Client) FindKnowledgeFolder(ctx context.Context, project, env, name string) (uint, error) {
	var list struct {
		Folders []struct {
			ID          uint   `json:"id"`
			Name        string `json:"name"`
			ParentID    *uint  `json:"parent_id"`
			Environment string `json:"environment"`
		} `json:"folders"`
	}
	q := url.Values{"project_id": {project}, "environment": {env}}
	if err := c.do(ctx, "GET", "/api/v1/knowledge/folders?"+q.Encode(), nil, &list); err != nil {
		return 0, err
	}
	for _, f := range list.Folders {
		// 列表里可能带着项目通用库的目录（environment 为空），只认本环境库的。
		if f.Name == name && f.ParentID == nil && f.Environment == env {
			return f.ID, nil
		}
	}
	return 0, nil
}

// KnowledgeDocInfo 是知识库文档列表里评测关心的几项。
type KnowledgeDocInfo struct {
	ID          uint       `json:"id"`
	Title       string     `json:"title"`
	Outdated    bool       `json:"outdated"`     // 超过核实周期（“可能过期”）
	ReviewDue   *time.Time `json:"review_due"`   // 什么时候之后算过期
	IndexStatus string     `json:"index_status"` // 索引状态：ok / indexing（正在算向量）/ partial（只能按关键词检索）
}

// KnowledgeDocuments 列出目录里的文档（只看这一层）。
func (c *Client) KnowledgeDocuments(ctx context.Context, project, env string, folderID uint) ([]KnowledgeDocInfo, error) {
	var list struct {
		Documents []KnowledgeDocInfo `json:"documents"`
	}
	q := url.Values{"project_id": {project}, "environment": {env}, "folder_id": {strconv.Itoa(int(folderID))}, "in_folder": {"1"}}
	err := c.do(ctx, "GET", "/api/v1/knowledge/documents?"+q.Encode(), nil, &list)
	return list.Documents, err
}

// KnowledgeDoc 是一篇要导入的文档。
type KnowledgeDoc struct {
	Title      string
	Content    string
	ReviewDays int // 核实周期（天）；E5 要“超过核实周期”，写 1 天并提前一天导入
}

// EnsureKnowledgeDocument 在目录里找同名文档，没有就新建。返回 true 表示这次新建了。
// 已有同名文档时不更新内容：E5 要靠文档“建了超过一天”来过期，更新会重置核实时间。
func (c *Client) EnsureKnowledgeDocument(ctx context.Context, project, env string, folderID uint, doc KnowledgeDoc) (bool, error) {
	docs, err := c.KnowledgeDocuments(ctx, project, env, folderID)
	if err != nil {
		return false, err
	}
	for _, d := range docs {
		if d.Title == doc.Title {
			return false, nil
		}
	}
	body := map[string]any{
		"project_id": project, "environment": env, "folder_id": folderID,
		"title": doc.Title, "content": doc.Content, "owner": "评测程序", "review_days": doc.ReviewDays,
		"note": "simpleops-eval 导入的评测专用文档", "sensitive": "mask",
	}
	return true, c.do(ctx, "POST", "/api/v1/knowledge/documents", body, nil)
}
