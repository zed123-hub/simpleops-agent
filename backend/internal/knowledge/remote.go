package knowledge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/zed123-hub/simpleops-agent/internal/kbapi"
)

// 围绕自家知识库的功能：经知识库平台的 HTTP 接口读写（同一个接口令牌）。
//   - 开发助手（devwork.Knowledge）：读范本和现状、按类别列开发资料、合并定稿发布；
//   - 故障复盘草稿（incident.DraftWriter）：故障解决时写进故障所在环境的环境库，审核后才进检索。
// 写入走知识库平台给程序用的 /api/v1/knowledge/integration/… 接口（令牌角色要“运维”），
// 操作人写 Agent 这边的用户名，知识库平台记进版本和操作日志。
// 数据结构见 kbapi 包（和知识库平台的接口约定 contract/knowledge-api.json 核对过）。

// 知识库平台接口返回的错误认回 kbapi 的错误，开发助手里按错误种类处理（例如“同名”时换个名字）。

func mapError(err error) error {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	for _, known := range kbapi.KnownErrors {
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
func (p *Platform) GetDocument(ctx context.Context, docID uint) (*kbapi.DocumentView, error) {
	var view kbapi.DocumentView
	if err := p.do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/knowledge/documents/%d", docID), nil, nil, &view, ""); err != nil {
		return nil, err
	}
	return &view, nil
}

// CreateDocument 新建文档（开发资料定稿发布）。
func (p *Platform) CreateDocument(ctx context.Context, in kbapi.DocumentInput) (*kbapi.SaveResult, error) {
	var res kbapi.SaveResult
	project, env, ok := p.MapLibrary(ctx, in.ProjectID, in.Environment)
	if !ok {
		return nil, ErrNoEnvLibrary
	}
	err := p.do(ctx, http.MethodPost, "/api/v1/knowledge/integration/documents", nil, kbapi.CreateDocumentRequest{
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
func (p *Platform) SaveContent(ctx context.Context, docID uint, in kbapi.ContentInput) (*kbapi.SaveResult, error) {
	var res kbapi.SaveResult
	err := p.do(ctx, http.MethodPut, fmt.Sprintf("/api/v1/knowledge/integration/documents/%d/content", docID), nil,
		kbapi.SaveContentRequest{Content: in.Content, Note: in.Note, Sensitive: in.Sensitive}, &res, in.By)
	if err != nil {
		return nil, err
	}
	return &res, nil
}

// libraryValues 是“哪个库”的查询参数（已经换算成知识库平台的项目和环境库）。
func (p *Platform) libraryValues(ctx context.Context, lib kbapi.Library) (url.Values, error) {
	project, env, ok := p.MapLibrary(ctx, lib.ProjectID, lib.Environment)
	if !ok {
		return nil, ErrNoEnvLibrary
	}
	return url.Values{"project_id": {project}, "environment": {env}}, nil
}

// ListDocuments 列出库里的文档。
func (p *Platform) ListDocuments(ctx context.Context, f kbapi.ListFilter) ([]kbapi.DocumentSummary, error) {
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
		Documents []kbapi.DocumentSummary `json:"documents"`
	}
	if err := p.do(ctx, http.MethodGet, "/api/v1/knowledge/documents", q, nil, &out, ""); err != nil {
		return nil, err
	}
	return out.Documents, nil
}

// ListVersions 列出文档的全部版本（不含正文）。
func (p *Platform) ListVersions(ctx context.Context, docID uint) ([]kbapi.Version, error) {
	var out struct {
		Versions []kbapi.Version `json:"versions"`
	}
	if err := p.do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/knowledge/documents/%d/versions", docID), nil, nil, &out, ""); err != nil {
		return nil, err
	}
	return out.Versions, nil
}

// ListFolders 列出库里的目录。
func (p *Platform) ListFolders(ctx context.Context, lib kbapi.Library) ([]kbapi.Folder, error) {
	var out struct {
		Folders []kbapi.Folder `json:"folders"`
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
func (p *Platform) CreateFolder(ctx context.Context, lib kbapi.Library, parentID *uint, name, by string) (*kbapi.Folder, error) {
	var f kbapi.Folder
	project, env, ok := p.MapLibrary(ctx, lib.ProjectID, lib.Environment)
	if !ok {
		return nil, ErrNoEnvLibrary
	}
	err := p.do(ctx, http.MethodPost, "/api/v1/knowledge/integration/folders", nil, kbapi.CreateFolderRequest{
		ProjectID: project, Environment: env, ParentID: parentID, Name: name,
	}, &f, by)
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// RenameFolder 给目录改名。
func (p *Platform) RenameFolder(ctx context.Context, id uint, name string) (*kbapi.Folder, error) {
	var f kbapi.Folder
	if err := p.do(ctx, http.MethodPatch, fmt.Sprintf("/api/v1/knowledge/integration/folders/%d", id), nil,
		kbapi.RenameFolderRequest{Name: name}, &f, ""); err != nil {
		return nil, err
	}
	return &f, nil
}

// CreateIncidentDraft 把已解决的故障写成复盘草稿（incident.DraftWriter）。
func (p *Platform) CreateIncidentDraft(ctx context.Context, projectID, environment, title, content, originRef, by string) (uint, error) {
	var out kbapi.IncidentDraftResponse
	project, env, ok := p.MapLibrary(ctx, projectID, environment)
	if !ok {
		return 0, ErrNoEnvLibrary
	}
	err := p.do(ctx, http.MethodPost, "/api/v1/knowledge/integration/incident-drafts", nil, kbapi.IncidentDraftRequest{
		ProjectID: project, Environment: env, Title: title, Content: content, OriginRef: originRef,
	}, &out, by)
	if err != nil {
		return 0, err
	}
	return out.DocumentID, nil
}
