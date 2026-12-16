package kbmcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
)

// Deps 是 MCP 服务需要的东西。
type Deps struct {
	Knowledge *rag.Service
	// Inventory 是知识库平台自己的“项目和库”（只有项目和环境，没有服务器）。
	Inventory *inventory.Inventory
	// PublicURL 是知识库平台网页的地址（例如 https://kb.example.com），结果里的 url 用它拼；为空时给相对地址。
	PublicURL string
	Version   string
}

// 检索最多返回的段数（标准调用方可能要得多一些，比 Agent 的上限 8 宽）。
const maxTopK = 20

// NewServer 创建 MCP 服务（只有 search 和 fetch 两个只读工具）。
func NewServer(d Deps) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "simpleops-knowledge", Title: "SimpleOps Knowledge", Version: d.Version},
		&mcp.ServerOptions{Instructions: "SimpleOps 知识库：search 按问题检索项目的运维手册、架构说明、故障复盘等资料，" +
			"返回命中的段落；fetch 按 search 结果里的 id 取整篇文档的当前版本。每个项目有通用库，每个环境有自己的环境库，" +
			"按 project + environment 查这个环境的环境库和项目通用库。"})
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(false)}
	mcp.AddTool(server, &mcp.Tool{
		Name:        ToolSearch,
		Title:       "检索知识库",
		Description: "在知识库里按问题检索相关段落（关键词 + 向量混合检索，可能再重排）。返回的每一段带文档 id、标题、原文地址和正文。",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in SearchInput) (*mcp.CallToolResult, SearchOutput, error) {
		out, err := d.search(ctx, allowedOf(req), in)
		return nil, out, err
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        ToolFetch,
		Title:       "取文档全文",
		Description: "按 search 结果里的 id 取整篇文档当前版本的正文。",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in FetchInput) (*mcp.CallToolResult, FetchOutput, error) {
		out, err := d.fetch(ctx, allowedOf(req), in)
		return nil, out, err
	})
	return server
}

// Handler 返回挂在 /mcp 上的 HTTP 处理器（无会话模式：每个请求独立，多实例、重启都不受影响）。
// 登录校验在外面（httpapi 的接口令牌校验）做；令牌限定的项目由外面用 WithCaller 放进请求，
// 这里经 MCP SDK 的令牌信息（TokenInfo）交给 search、fetch。
func Handler(d Deps) http.Handler {
	server := NewServer(d)
	inner := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		// 本来是防 DNS 重绑定：放在 Nginx 后面时请求从 127.0.0.1 来、Host 是对外域名，会被误拒。这里每个请求都要令牌，不需要它。
		DisableLocalhostProtection: true,
	})
	verify := func(ctx context.Context, _ string, r *http.Request) (*auth.TokenInfo, error) {
		projects, _ := r.Context().Value(callerKey{}).([]string)
		return &auth.TokenInfo{Extra: map[string]any{extraProjects: projects}}, nil
	}
	return auth.RequireBearerToken(verify, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})(inner)
}

type callerKey struct{}

const extraProjects = "simpleops_projects"

// WithCaller 记下调用方（接口令牌）限定的项目，空表示不限。httpapi 在把请求交给 Handler 之前调用。
func WithCaller(ctx context.Context, projects []string) context.Context {
	return context.WithValue(ctx, callerKey{}, projects)
}

// allowed 是调用方限定的项目（nil 表示不限）。
type allowed []string

func allowedOf(req *mcp.CallToolRequest) allowed {
	if req == nil || req.Extra == nil || req.Extra.TokenInfo == nil {
		return nil
	}
	projects, _ := req.Extra.TokenInfo.Extra[extraProjects].([]string)
	return projects
}

func (a allowed) has(id string) bool {
	if len(a) == 0 {
		return true
	}
	for _, x := range a {
		if x == id {
			return true
		}
	}
	return false
}

func (d Deps) search(ctx context.Context, caller allowed, in SearchInput) (SearchOutput, error) {
	text := strings.TrimSpace(in.Query)
	if text == "" {
		return SearchOutput{}, errors.New("query 不能为空")
	}
	project, err := d.project(caller, in.Project)
	if err != nil {
		return SearchOutput{}, err
	}
	mode := rag.Mode(strings.TrimSpace(in.Mode))
	switch mode {
	case rag.ModeAuto, rag.ModeKeyword, rag.ModeVector, rag.ModeHybrid, rag.ModeHybridRerank:
	default:
		return SearchOutput{}, fmt.Errorf("mode 只能是 keyword、vector、hybrid、hybrid_rerank 或不填")
	}
	res, err := d.Knowledge.Search(ctx, rag.Query{
		ProjectID: project, Environment: strings.TrimSpace(in.Environment), Service: strings.TrimSpace(in.Service),
		Text: text, TopK: min(max(in.TopK, 0), maxTopK), Mode: mode,
	})
	if err != nil {
		return SearchOutput{}, err
	}
	out := SearchOutput{Results: make([]SearchResult, 0, len(res.Hits)), Mode: string(res.Mode), Notes: res.Notes}
	for _, h := range res.Hits {
		content := h.Content
		meta := HitMeta{Hit: h, Project: project, Library: rag.LibraryLabel(h.Environment)}
		meta.Content = ""
		out.Results = append(out.Results, SearchResult{
			ID:       strconv.FormatUint(uint64(h.DocumentID), 10),
			Title:    rag.DisplayName(h.Title, h.FileName),
			URL:      d.DocumentURL(h.DocumentID, h.VersionNo, h.Seq),
			Text:     content,
			Metadata: meta,
		})
	}
	return out, nil
}

func (d Deps) fetch(ctx context.Context, caller allowed, in FetchInput) (FetchOutput, error) {
	id, err := strconv.ParseUint(strings.TrimSpace(in.ID), 10, 64)
	if err != nil || id == 0 {
		return FetchOutput{}, fmt.Errorf("id 应该是 search 结果里的文档编号（数字）")
	}
	view, err := d.Knowledge.GetDocument(ctx, uint(id))
	if err != nil {
		return FetchOutput{}, err
	}
	// 草稿（例如还没审核的故障复盘）不进检索，也不给取全文；令牌不允许的项目当作没有。
	if view.Status != rag.StatusPublished || view.Version == nil || !caller.has(view.ProjectID) {
		return FetchOutput{}, rag.ErrDocumentNotFound
	}
	v := view.Version
	out := FetchOutput{
		ID: in.ID, Title: view.DisplayName, Text: v.Content, URL: d.DocumentURL(view.ID, v.VersionNo, 0),
		Metadata: DocMeta{
			DocumentID: view.ID, VersionNo: v.VersionNo, Project: view.ProjectID, Environment: view.Environment,
			Library: rag.LibraryLabel(view.Environment), Path: view.Path, FileName: view.FileName, FileKind: v.FileKind,
			Format: v.Format, Language: v.Language, Owner: view.Owner, LastVerifiedAt: view.LastVerifiedAt,
			Outdated: view.Outdated, UpdatedAt: view.UpdatedAt,
		},
	}
	if view.Outdated {
		out.Warnings = append(out.Warnings, "这篇文档已超过核实周期没有核实，内容可能过期")
	}
	return out, nil
}

// project 决定查哪个项目：填了就用（必须登记过，令牌限定了项目时必须在里面）；
// 没填时调用方能看到的项目只有一个就用它。
func (d Deps) project(caller allowed, id string) (string, error) {
	id = strings.TrimSpace(id)
	var projects []inventory.Project
	for _, p := range d.Inventory.Projects() {
		if caller.has(p.ID) {
			projects = append(projects, p)
		}
	}
	if id != "" {
		for _, p := range projects {
			if p.ID == id {
				return id, nil
			}
		}
		if !caller.has(id) {
			return "", fmt.Errorf("这个令牌只允许项目 %s，不能查项目 %q", strings.Join(caller, "、"), id)
		}
		return "", fmt.Errorf("知识库平台没有项目 %q：请在知识库平台“项目和库”里建一个，或者在 Agent 的“设定 › 知识库”里选对项目", id)
	}
	if len(projects) == 1 {
		return projects[0].ID, nil
	}
	ids := make([]string, 0, len(projects))
	for _, p := range projects {
		ids = append(ids, p.ID)
	}
	if len(ids) == 0 {
		return "", errors.New("知识库平台还没有建项目")
	}
	return "", fmt.Errorf("知识库平台有多个项目，请用 project 指定：%s", strings.Join(ids, "、"))
}

// DocumentURL 是知识库平台网页上打开一篇文档（跳到第 seq 段）的地址。
func (d Deps) DocumentURL(docID uint, versionNo, seq int) string {
	u := fmt.Sprintf("%s/#/knowledge/%d?v=%d", strings.TrimRight(d.PublicURL, "/"), docID, versionNo)
	if seq > 0 {
		u += fmt.Sprintf("&chunk=%d", seq)
	}
	return u
}

func boolPtr(b bool) *bool { return &b }
