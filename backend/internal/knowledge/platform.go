package knowledge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/kbmcp"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
)

// 自家知识库（SimpleOps Knowledge，单独安装的另一个程序）的连接。
//
//   - 管理员在 Agent 的“设定 › 知识库”里填知识库平台的地址和接口令牌（令牌在知识库平台“设定 › 接口令牌”里建，
//     角色选“运维”才能发布复盘草稿和开发资料）。也可以在 config.yaml 的 knowledge 段写好（网页上保存过就以网页为准）。
//   - 检索走 MCP（和别人接这个知识库一样，不开后门）；
//     发布复盘草稿、开发资料，以及来源预览、开发助手选范本时读文档，走知识库平台的 HTTP 接口（同一个令牌）。
//   - 设置存在 app_settings 表 name='knowledge_platform' 的一行里，令牌用 secret.key 加密。

// OwnSourceName 是自家知识库在来源卡片上的名字。
const OwnSourceName = "SimpleOps 知识库"

const settingsRow = "knowledge_platform"

// ErrNotConfigured 表示还没有接自家知识库。
var ErrNotConfigured = errors.New("还没有接 SimpleOps 知识库（设定 › 知识库）")

// ErrInvalid 表示页面填的设置不对。
var ErrInvalid = errors.New("参数不对")

// Connection 是连接知识库平台要的东西。
type Connection struct {
	URL   string // 例如 http://127.0.0.1:18900（Agent 能连到的地址）
	Token string // 知识库平台发的接口令牌（sok_ 开头）
}

func (c Connection) ok() bool { return c.URL != "" && c.Token != "" }

// saved 是存下来的设置。
type saved struct {
	URL         string `json:"url"`
	TokenCipher string `json:"token_cipher,omitempty"`
	TokenHint   string `json:"token_hint,omitempty"`
	// Project 是这套 Agent 对应知识库平台的哪个项目（空 = 自动：同 ID 的项目，或者令牌只能看到一个项目时用它）。
	Project string `json:"project,omitempty"`
	// Libraries 是每个 Agent 环境查知识库平台项目里的哪个环境库（Agent 环境 ID → 环境库 ID）。
	// 没写的环境默认用同 ID 的环境库（没有同 ID 的就只查通用库）；NoLibrary 表示只查通用库。
	Libraries map[string]string `json:"libraries,omitempty"`
}

type settingRow struct {
	Name      string `gorm:"primaryKey"`
	Value     []byte `gorm:"type:jsonb"`
	UpdatedBy string
	UpdatedAt time.Time
}

func (settingRow) TableName() string { return "app_settings" }

// Info 是知识库平台 GET /api/v1/info 的回答。
type Info struct {
	Product   string `json:"product"` // 固定是 simpleops-knowledge
	Version   string `json:"version"`
	PublicURL string `json:"public_url"` // 用户浏览器打开知识库平台的地址（侧栏“知识库”跳过去）
	Principal struct {
		Name     string   `json:"name"`
		Role     string   `json:"role"`
		Projects []string `json:"projects,omitempty"` // 令牌限定的项目（空 = 不限）
	} `json:"principal"`
	// Projects 是令牌能看到的项目：每个项目一个通用库，每个环境一个环境库。
	Projects []KBProject `json:"projects"`
}

// KBProject 是知识库平台上的一个项目和它的环境库。
type KBProject struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	Environments []KBEnvironment `json:"environments"`
}

// KBEnvironment 是项目下的一个环境库。
type KBEnvironment struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color,omitempty"`
}

// View 是给页面看的设置（不含令牌）。
type View struct {
	Configured bool   `json:"configured"`
	URL        string `json:"url"`
	HasToken   bool   `json:"has_token"`
	TokenHint  string `json:"token_hint,omitempty"`
	FromConfig bool   `json:"from_config"` // 用的是 config.yaml 里的设置（网页上没保存过）
	UpdatedBy  string `json:"updated_by,omitempty"`
	// 下面是连上之后知识库平台报来的（连不上时 Error 说明原因）。
	PublicURL string `json:"public_url,omitempty"`
	Version   string `json:"version,omitempty"`
	Role      string `json:"role,omitempty"`
	Error     string `json:"error,omitempty"`
	// Project 是选的知识库项目（空 = 自动）；Projects 是令牌能看到的项目（页面下拉框用）。
	Project  string      `json:"project,omitempty"`
	Projects []KBProject `json:"projects,omitempty"`
}

// Input 是页面上填写的设置。Token 留空表示沿用已保存的令牌；Clear 表示断开（不再接自家知识库）。
// Project 是选的知识库项目（空 = 自动）。
type Input struct {
	URL     string `json:"url"`
	Token   string `json:"token"`
	Project string `json:"project"`
	Clear   bool   `json:"clear"`
}

// Platform 是自家知识库的连接。
type Platform struct {
	db       *gorm.DB
	sealer   *secretbox.Sealer
	defaults Connection // config.yaml 里写的（网页上没保存过时用）
	version  string
	log      *slog.Logger
	client   *http.Client

	mu     sync.Mutex
	loaded bool
	conn   Connection
	info   *Info
	infoAt time.Time
	mcp    *mcpclient.Manager // 只连知识库平台；换设置时整个关掉重建
}

// NewPlatform 创建连接。defaults 是 config.yaml 里写的地址和令牌（可以为空）。
func NewPlatform(db *gorm.DB, sealer *secretbox.Sealer, defaults Connection, version string, logger *slog.Logger) *Platform {
	if logger == nil {
		logger = slog.Default()
	}
	defaults.URL = strings.TrimRight(strings.TrimSpace(defaults.URL), "/")
	return &Platform{db: db, sealer: sealer, defaults: defaults, version: version, log: logger,
		client: &http.Client{Timeout: 60 * time.Second}, mcp: mcpclient.NewManager(version, nil)}
}

// load 读设置（读一次缓存起来，保存时刷新）。
func (p *Platform) load(ctx context.Context) (Connection, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.loaded {
		return p.conn, nil
	}
	v, _, found, err := p.read(ctx)
	if err != nil {
		return Connection{}, err
	}
	conn := p.defaults
	if found {
		conn = Connection{URL: v.URL}
		if v.TokenCipher != "" {
			if conn.Token, err = p.sealer.Open(v.TokenCipher); err != nil {
				return Connection{}, errors.New("知识库平台的令牌无法解密，请在“设定 › 知识库”里重新填写")
			}
		}
	}
	p.conn, p.loaded = conn, true
	return conn, nil
}

func (p *Platform) read(ctx context.Context) (saved, string, bool, error) {
	var rows []settingRow
	if err := p.db.WithContext(ctx).Where("name = ?", settingsRow).Limit(1).Find(&rows).Error; err != nil {
		return saved{}, "", false, err
	}
	if len(rows) == 0 {
		return saved{}, "", false, nil
	}
	var v saved
	if err := json.Unmarshal(rows[0].Value, &v); err != nil {
		return saved{}, "", false, nil
	}
	return v, rows[0].UpdatedBy, true, nil
}

// Configured 说明接没接自家知识库（填了地址和令牌）。
func (p *Platform) Configured(ctx context.Context) bool {
	conn, err := p.load(ctx)
	return err == nil && conn.ok()
}

// View 返回给页面看的设置，并试着连一下知识库平台（结果缓存 1 分钟）。
func (p *Platform) View(ctx context.Context) (*View, error) {
	v, by, found, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	conn, err := p.load(ctx)
	if err != nil {
		return &View{URL: v.URL, HasToken: v.TokenCipher != "", Error: err.Error()}, nil
	}
	view := &View{Configured: conn.ok(), URL: conn.URL, HasToken: conn.Token != "", FromConfig: !found && p.defaults.URL != "",
		UpdatedBy: by, TokenHint: v.TokenHint, Project: v.Project}
	if view.FromConfig && len(conn.Token) > 4 {
		view.TokenHint = conn.Token[len(conn.Token)-4:]
	}
	if !view.Configured {
		return view, nil
	}
	info, err := p.Info(ctx)
	if err != nil {
		view.Error = err.Error()
		return view, nil
	}
	view.PublicURL, view.Version, view.Role = info.PublicURL, info.Version, info.Principal.Role
	view.Projects = info.Projects
	return view, nil
}

// Info 返回知识库平台的信息（缓存 1 分钟）。
func (p *Platform) Info(ctx context.Context) (*Info, error) {
	p.mu.Lock()
	if p.info != nil && time.Since(p.infoAt) < time.Minute {
		info := p.info
		p.mu.Unlock()
		return info, nil
	}
	p.mu.Unlock()
	conn, err := p.load(ctx)
	if err != nil {
		return nil, err
	}
	if !conn.ok() {
		return nil, ErrNotConfigured
	}
	info, err := fetchInfo(ctx, p.client, conn)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.info, p.infoAt = info, time.Now()
	p.mu.Unlock()
	return info, nil
}

// fetchInfo 读知识库平台的 /api/v1/info，顺便确认令牌能用、对方确实是 SimpleOps 知识库。
func fetchInfo(ctx context.Context, client *http.Client, conn Connection) (*Info, error) {
	var info Info
	if err := doJSON(ctx, client, conn, http.MethodGet, "/api/v1/info", nil, nil, &info, ""); err != nil {
		return nil, err
	}
	if info.Product != "simpleops-knowledge" {
		return nil, fmt.Errorf("%s 不是 SimpleOps 知识库平台（地址填成 Agent 自己了？）", conn.URL)
	}
	return &info, nil
}

// Test 用页面填的设置试连：读平台信息（令牌对不对），再连 MCP 列出工具（检索能不能用）。
func (p *Platform) Test(ctx context.Context, in Input) (*Info, error) {
	conn, err := p.resolve(ctx, in)
	if err != nil {
		return nil, err
	}
	info, err := fetchInfo(ctx, p.client, conn)
	if err != nil {
		return nil, err
	}
	mgr := mcpclient.NewManager(p.version, nil)
	defer mgr.Close()
	tools, missing, err := mgr.Tools(ctx, "knowledge/test", mcpServer(conn))
	if err != nil {
		return nil, fmt.Errorf("令牌能用，但连不上知识库的 MCP 接口：%w", err)
	}
	if len(missing) > 0 || len(tools) == 0 {
		return nil, fmt.Errorf("知识库平台没有提供检索工具（%s），版本可能太旧", strings.Join(missing, "、"))
	}
	return info, nil
}

// resolve 检查页面填写的设置；令牌留空时沿用已保存的（地址可以改）。
func (p *Platform) resolve(ctx context.Context, in Input) (Connection, error) {
	raw := strings.TrimRight(strings.TrimSpace(in.URL), "/")
	u, err := url.Parse(raw)
	if raw == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Connection{}, fmt.Errorf("%w：地址要写成 http(s)://主机:端口，例如 http://127.0.0.1:18900", ErrInvalid)
	}
	conn := Connection{URL: raw, Token: strings.TrimSpace(in.Token)}
	if conn.Token == "" {
		current, err := p.load(ctx)
		if err != nil {
			return Connection{}, err
		}
		conn.Token = current.Token
	}
	if conn.Token == "" {
		return Connection{}, fmt.Errorf("%w：请填写知识库平台发的接口令牌", ErrInvalid)
	}
	return conn, nil
}

// Save 保存设置：先试连，通过了才保存。Clear 时清空（不再接自家知识库；config.yaml 里写的也不用了）。
func (p *Platform) Save(ctx context.Context, in Input, by string) (*View, error) {
	value := saved{}
	var conn Connection
	if !in.Clear {
		var err error
		if conn, err = p.resolve(ctx, in); err != nil {
			return nil, err
		}
		info, err := p.Test(ctx, Input{URL: conn.URL, Token: conn.Token})
		if err != nil {
			return nil, err
		}
		value.Project = strings.TrimSpace(in.Project)
		if value.Project != "" && findProject(info.Projects, value.Project) == nil {
			return nil, fmt.Errorf("%w：这个令牌看不到知识库项目 %q", ErrInvalid, value.Project)
		}
		// 每个环境选的环境库留着（换地址、换令牌不用重选；对不上的到侧栏“知识库”页里看得到）
		if old, _, found, err := p.read(ctx); err == nil && found && old.Project == value.Project {
			value.Libraries = old.Libraries
		}
		value.URL = conn.URL
		if value.TokenCipher, err = p.sealer.Seal(conn.Token); err != nil {
			return nil, err
		}
		value.TokenHint = conn.Token[max(0, len(conn.Token)-4):]
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	r := settingRow{Name: settingsRow, Value: raw, UpdatedBy: by, UpdatedAt: time.Now().UTC()}
	if err := p.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "name"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_by", "updated_at"}),
	}).Create(&r).Error; err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.loaded, p.conn, p.info = true, conn, nil
	old := p.mcp
	p.mcp = mcpclient.NewManager(p.version, nil)
	p.mu.Unlock()
	old.Close()
	return p.View(ctx)
}

// Close 关掉 MCP 连接（服务退出时）。
func (p *Platform) Close() {
	p.mu.Lock()
	mgr := p.mcp
	p.mu.Unlock()
	mgr.Close()
}

// mcpServer 把知识库平台写成一个 MCP 接入（只在内存里，不进资源登记）。
func mcpServer(conn Connection) inventory.MCPServer {
	return inventory.MCPServer{
		ID: "simpleops-knowledge", Name: OwnSourceName, Transport: inventory.MCPTransportHTTP,
		URL:            conn.URL + "/mcp",
		Headers:        map[string]string{"Authorization": "Bearer " + conn.Token},
		AllowedTools:   []string{kbmcp.ToolSearch, kbmcp.ToolFetch},
		TimeoutSeconds: 30,
	}
}

// call 调用知识库平台的一个 MCP 工具，把结构化结果解析到 out。
func (p *Platform) call(ctx context.Context, tool string, args any, out any) error {
	conn, err := p.load(ctx)
	if err != nil {
		return err
	}
	if !conn.ok() {
		return ErrNotConfigured
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	var argMap map[string]any
	if err := json.Unmarshal(raw, &argMap); err != nil {
		return err
	}
	p.mu.Lock()
	mgr := p.mcp
	p.mu.Unlock()
	result, err := mgr.Call(ctx, "knowledge/simpleops", mcpServer(conn), tool, argMap)
	if err != nil {
		return err
	}
	if result.IsError {
		return fmt.Errorf("%s", truncate(textOf(result), 300))
	}
	var body []byte
	if result.StructuredContent != nil {
		body, err = json.Marshal(result.StructuredContent)
	} else {
		body, err = []byte(textOf(result)), nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("知识库平台返回的结果看不懂：%w", err)
	}
	return nil
}

// ownSource 是自家知识库这个来源。
type ownSource struct{ p *Platform }

func (s *ownSource) id() string   { return OwnSourceID }
func (s *ownSource) name() string { return OwnSourceName }

func (s *ownSource) search(ctx context.Context, q Query) ([]Hit, []string, error) {
	var out kbmcp.SearchOutput
	target := s.p.Target(ctx, inventory.Scope{ProjectID: q.ProjectID, Environment: q.Environment})
	err := s.p.call(ctx, kbmcp.ToolSearch, kbmcp.SearchInput{
		Query: q.Text, Project: target.Project, Environment: target.Library, Service: q.Service, TopK: q.TopK, Mode: string(q.Mode),
	}, &out)
	if err != nil {
		return nil, nil, err
	}
	hits := make([]Hit, 0, len(out.Results))
	for _, r := range out.Results {
		meta := r.Metadata
		meta.Content = r.Text
		updated := meta.LastVerifiedAt
		hits = append(hits, Hit{
			SourceID: OwnSourceID, SourceName: OwnSourceName, ID: r.ID, Title: r.Title, URL: r.URL,
			Content: r.Text, Score: meta.Score, UpdatedAt: updated, Own: &meta,
		})
	}
	return hits, out.Notes, nil
}

// Fetch 取自家知识库一篇文档当前版本的全文（MCP fetch）。
func (p *Platform) Fetch(ctx context.Context, id string) (*kbmcp.FetchOutput, error) {
	var out kbmcp.FetchOutput
	if err := p.call(ctx, kbmcp.ToolFetch, kbmcp.FetchInput{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ---- HTTP 接口 ----

// APIError 是知识库平台接口返回的错误（{"error": "原因"}）。
type APIError struct {
	Status  int
	Message string
	Body    []byte
}

func (e *APIError) Error() string { return e.Message }

// doJSON 调知识库平台的一个接口。body 不为空时作为 JSON 发出去；out 不为空时把回答解析进去。
// operator 是操作人（Agent 这边的用户名），知识库平台记进版本和操作日志。
func doJSON(ctx context.Context, client *http.Client, conn Connection, method, path string, query url.Values, body, out any, operator string) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	resp, err := send(ctx, client, conn, method, path, query, reader, "application/json", operator)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return apiError(resp.StatusCode, raw)
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// send 发一个请求（带令牌），不读回答。
func send(ctx context.Context, client *http.Client, conn Connection, method, path string, query url.Values, body io.Reader, contentType, operator string) (*http.Response, error) {
	u := conn.URL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+conn.Token)
	req.Header.Set("Accept", "application/json")
	if body != nil && contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if operator != "" {
		req.Header.Set("X-Operator", url.QueryEscape(operator))
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连不上知识库平台 %s：%w", conn.URL, err)
	}
	return resp, nil
}

func apiError(status int, raw []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &e)
	msg := e.Error
	if msg == "" {
		msg = fmt.Sprintf("知识库平台返回 HTTP %d", status)
	}
	if status == http.StatusUnauthorized {
		msg = "知识库平台不认这个令牌（可能已作废），请在“设定 › 知识库”里换一个：" + msg
	}
	return &APIError{Status: status, Message: msg, Body: raw}
}

// Do 调知识库平台的一个接口（开发助手、复盘草稿用）。
func (p *Platform) Do(ctx context.Context, method, path string, query url.Values, body, out any, operator string) error {
	conn, err := p.load(ctx)
	if err != nil {
		return err
	}
	if !conn.ok() {
		return ErrNotConfigured
	}
	return doJSON(ctx, p.client, conn, method, path, query, body, out, operator)
}

// Forward 把浏览器的一个只读请求原样转给知识库平台（来源预览、开发助手选范本），回答由调用方转回浏览器。
func (p *Platform) Forward(ctx context.Context, method, pathAndQuery string, body io.Reader, contentType string) (*http.Response, error) {
	conn, err := p.load(ctx)
	if err != nil {
		return nil, err
	}
	if !conn.ok() {
		return nil, ErrNotConfigured
	}
	path, rawQuery, _ := strings.Cut(pathAndQuery, "?")
	query, _ := url.ParseQuery(rawQuery)
	return send(ctx, p.client, conn, method, path, query, body, contentType, "")
}
