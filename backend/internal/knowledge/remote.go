package knowledge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/zed123-hub/simpleops-agent/internal/rag"
)

// 围绕自家知识库的功能：经知识库平台的 HTTP 接口读写（同一个接口令牌）。
//   - 开发助手（devwork.Knowledge）：读范本和现状、按类别列开发资料、合并定稿发布；
//   - 故障复盘草稿（incident.DraftWriter）：故障解决时写进故障所在环境的环境库，审核后才进检索。
// 写入走知识库平台给程序用的 /api/v1/knowledge/integration/… 接口（令牌角色要“运维”），
// 操作人写 Agent 这边的用户名，知识库平台记进版本和操作日志。
// 数据结构用 rag 包里的类型（知识库平台的接口就是按它们返回的）。

// 知识库平台接口返回的错误认回 rag 的错误，开发助手里按错误种类处理（例如“同名”时换个名字）。
var knownErrors = []error{rag.ErrNameTaken, rag.ErrFolderNotFound, rag.ErrDocumentNotFound, rag.ErrVersionNotFound, rag.ErrNoFile}

func mapError(err error) error {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	for _, known := range knownErrors {
		if strings.HasPrefix(apiErr.Message, known.Error()) {
			if apiErr.Message == known.Error() {
				return known
			}
			return fmt.Errorf("%w%s", known, strings.TrimPrefix(apiErr.Message, known.Error()))
		}
	}
	return err
}

func (p *Platform) do(ctx context.Context, method, path string, query url.Values, body, out any, operator string) error {
	return mapError(p.Do(ctx, method, path, query, body, out, operator))
}

// GetDocument 打开一篇文档（属性、显示的版本内容、片段位置）。
func (p *Platform) GetDocument(ctx context.Context, docID uint) (*rag.DocumentView, error) {
	var view rag.DocumentView
	if err := p.do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/knowledge/documents/%d", docID), nil, nil, &view, ""); err != nil {
		return nil, err
	}
	return &view, nil
}

// integrationDocument 是 POST /api/v1/knowledge/integration/documents 的请求。
type integrationDocument struct {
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

// CreateDocument 新建文档（开发资料定稿发布）。
func (p *Platform) CreateDocument(ctx context.Context, in rag.DocumentInput) (*rag.SaveResult, error) {
	var res rag.SaveResult
	project, env, ok := p.MapLibrary(ctx, in.ProjectID, in.Environment)
	if !ok {
		return nil, ErrNoEnvLibrary
	}
	err := p.do(ctx, http.MethodPost, "/api/v1/knowledge/integration/documents", nil, integrationDocument{
		ProjectID: project, Environment: env, FolderID: in.FolderID, Title: in.Title, Content: in.Content,
		Services: in.Services, Owner: in.Owner, ReviewDays: in.ReviewDays, Note: in.Note, Origin: in.Origin, OriginRef: in.OriginRef,
		Draft: in.Draft, Sensitive: in.Sensitive,
	}, &res, in.By)
	if err != nil {
		return nil, err
	}
	return &res, nil
}

// SaveContent 保存新的正文（内容变了才新建版本）。
func (p *Platform) SaveContent(ctx context.Context, docID uint, in rag.ContentInput) (*rag.SaveResult, error) {
	var res rag.SaveResult
	err := p.do(ctx, http.MethodPut, fmt.Sprintf("/api/v1/knowledge/integration/documents/%d/content", docID), nil,
		map[string]string{"content": in.Content, "note": in.Note, "sensitive": in.Sensitive}, &res, in.By)
	if err != nil {
		return nil, err
	}
	return &res, nil
}

// libraryValues 是“哪个库”的查询参数（已经换算成知识库平台的项目和环境库）。
func (p *Platform) libraryValues(ctx context.Context, lib rag.Library) (url.Values, error) {
	project, env, ok := p.MapLibrary(ctx, lib.ProjectID, lib.Environment)
	if !ok {
		return nil, ErrNoEnvLibrary
	}
	return url.Values{"project_id": {project}, "environment": {env}}, nil
}

// ListDocuments 列出库里的文档。
func (p *Platform) ListDocuments(ctx context.Context, f rag.ListFilter) ([]rag.DocumentSummary, error) {
	q, err := p.libraryValues(ctx, f.Library)
	if err != nil {
		return nil, err
	}
	if f.InFolder {
		q.Set("in_folder", "1")
	}
	if f.FolderID != nil {
		q.Set("folder_id", strconv.FormatUint(uint64(*f.FolderID), 10))
	}
	if f.Query != "" {
		q.Set("q", f.Query)
	}
	if f.Status != "" {
		q.Set("status", f.Status)
	}
	if f.OnlyOutdated {
		q.Set("outdated", "1")
	}
	var out struct {
		Documents []rag.DocumentSummary `json:"documents"`
	}
	if err := p.do(ctx, http.MethodGet, "/api/v1/knowledge/documents", q, nil, &out, ""); err != nil {
		return nil, err
	}
	return out.Documents, nil
}

// ListVersions 列出文档的全部版本（不含正文）。
func (p *Platform) ListVersions(ctx context.Context, docID uint) ([]rag.Version, error) {
	var out struct {
		Versions []rag.Version `json:"versions"`
	}
	if err := p.do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/knowledge/documents/%d/versions", docID), nil, nil, &out, ""); err != nil {
		return nil, err
	}
	return out.Versions, nil
}

// ListFolders 列出库里的目录。
func (p *Platform) ListFolders(ctx context.Context, lib rag.Library) ([]rag.Folder, error) {
	var out struct {
		Folders []rag.Folder `json:"folders"`
	}
	q, err := p.libraryValues(ctx, lib)
	if err != nil {
		return nil, err
	}
	if err := p.do(ctx, http.MethodGet, "/api/v1/knowledge/folders", q, nil, &out, ""); err != nil {
		return nil, err
	}
	return out.Folders, nil
}

// CreateFolder 在库里建目录。
func (p *Platform) CreateFolder(ctx context.Context, lib rag.Library, parentID *uint, name, by string) (*rag.Folder, error) {
	var f rag.Folder
	project, env, ok := p.MapLibrary(ctx, lib.ProjectID, lib.Environment)
	if !ok {
		return nil, ErrNoEnvLibrary
	}
	err := p.do(ctx, http.MethodPost, "/api/v1/knowledge/integration/folders", nil, map[string]any{
		"project_id": project, "environment": env, "parent_id": parentID, "name": name,
	}, &f, by)
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// RenameFolder 给目录改名。
func (p *Platform) RenameFolder(ctx context.Context, id uint, name string) (*rag.Folder, error) {
	var f rag.Folder
	if err := p.do(ctx, http.MethodPatch, fmt.Sprintf("/api/v1/knowledge/integration/folders/%d", id), nil,
		map[string]any{"name": name}, &f, ""); err != nil {
		return nil, err
	}
	return &f, nil
}

// CreateIncidentDraft 把已解决的故障写成复盘草稿（incident.DraftWriter）。
func (p *Platform) CreateIncidentDraft(ctx context.Context, projectID, environment, title, content, originRef, by string) (uint, error) {
	var out struct {
		DocumentID uint `json:"document_id"`
	}
	project, env, ok := p.MapLibrary(ctx, projectID, environment)
	if !ok {
		return 0, ErrNoEnvLibrary
	}
	err := p.do(ctx, http.MethodPost, "/api/v1/knowledge/integration/incident-drafts", nil, map[string]string{
		"project_id": project, "environment": env, "title": title, "content": content, "origin_ref": originRef,
	}, &out, by)
	if err != nil {
		return 0, err
	}
	return out.DocumentID, nil
}
