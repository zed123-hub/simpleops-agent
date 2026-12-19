// Package vendordocs 是“联网查官方资料”（docs/design/28-联网查官方资料.md）：
// 中间件升级时内部资料可能过时，Agent 按环境里实际跑的版本，去软件的官方来源读发布说明和已知漏洞。
//
// 规则：
//   - 只连官方网站，像防火墙的出站白名单；数据外流要约束，不能带内部信息出去；
//   - 先做两件：①按实际版本精确查（先查清环境里的版本，再查当前 → 目标版本之间的变更和已知问题）；
//     ②优先读结构化的官方来源（Release Notes、CHANGELOG、GitHub Releases、漏洞公告），能直接读就不搜索。
//
// 所以这里没有“搜索”：每种软件在来源目录里写死官方地址模板（catalog.go），对外请求里只有产品和版本号。
// 开关默认关；无人值守（任务、故障自动调查）单独一个开关，也默认关。取回的内容缓存在数据库里。
package vendordocs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/background"
	"github.com/zed123-hub/simpleops-agent/internal/secretref"
)

const rowName = "vendor_docs"

// ErrInvalid 表示设置不合法。
var ErrInvalid = errors.New("设置不合法")

// Settings 是管理员在“设定 › 联网资料”里改的值。
type Settings struct {
	Enabled    bool     `json:"enabled"`    // 总开关，默认关
	Unattended bool     `json:"unattended"` // 无人值守（任务、故障自动调查）也能用，默认关
	Disabled   []string `json:"disabled"`   // 停用的内置来源编号
	Custom     []Source `json:"custom"`     // 管理员加的来源
	// GitHubTokenRef 是 GitHub 只读令牌的凭据引用（env: / file:，从“凭据”里选），可选：
	// 不带令牌每小时只能调 60 次 GitHub 接口，带了 5000 次。令牌只发给 GitHub 接口。
	GitHubTokenRef string `json:"github_token_ref"`
	// ProxyURL 是出站代理（http:// 或 https://，不能带账号），可选；不填时按服务的 HTTPS_PROXY 环境变量。
	ProxyURL string `json:"proxy_url"`
}

// SourceView 是页面上列出的一个来源。
type SourceView struct {
	Source
	Enabled bool     `json:"enabled"`
	Hosts   []string `json:"hosts"`
	Kinds   []Kind   `json:"kinds"` // 能查的种类
}

// View 是 GET 返回给页面的内容。
type View struct {
	Settings
	Sources   []SourceView `json:"sources"`
	Allowlist []string     `json:"allowlist"` // 出站白名单（按当前目录算出来的主机）
	UpdatedBy string       `json:"updated_by,omitempty"`
	UpdatedAt *time.Time   `json:"updated_at,omitempty"`
}

// Config 是服务的固定配置（测试里把官方接口换成本地模拟服务）。
type Config struct {
	UserAgent  string       // 例如 SimpleOps-Agent/v1.0.0（不带任何个人或环境信息）
	GitHubAPI  string       // 默认 https://api.github.com
	OSVAPI     string       // 默认 https://api.osv.dev
	HTTPClient *http.Client // 测试用；为空时按设置建（带代理）
	Builtins   []Source     // 测试用；为空时用内置目录
	Now        func() time.Time
}

// appRow 是 app_settings 表的一行（和 runsettings 共用这张表）。
type appRow struct {
	Name      string `gorm:"primaryKey"`
	Value     []byte `gorm:"type:jsonb"`
	UpdatedBy string
	UpdatedAt time.Time
}

func (appRow) TableName() string { return "app_settings" }

// Service 管设置和查询。
type Service struct {
	db  *gorm.DB
	cfg Config

	mu        sync.RWMutex
	settings  Settings
	updatedBy string
	updatedAt *time.Time
	client    *http.Client
}

// New 读出已保存的设置（没有就是默认：关）。
func New(ctx context.Context, db *gorm.DB, cfg Config) (*Service, error) {
	if cfg.GitHubAPI == "" {
		cfg.GitHubAPI = defaultGitHubAPI
	}
	if cfg.OSVAPI == "" {
		cfg.OSVAPI = defaultOSVAPI
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "SimpleOps-Agent"
	}
	if cfg.Builtins == nil {
		cfg.Builtins = builtinSources
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	s := &Service{db: db, cfg: cfg}
	var r appRow
	if db.WithContext(ctx).Where("name = ?", rowName).Limit(1).Find(&r).RowsAffected > 0 {
		var st Settings
		if err := json.Unmarshal(r.Value, &st); err != nil {
			return nil, fmt.Errorf("读联网资料设置失败: %w", err)
		}
		s.settings, s.updatedBy = st, r.UpdatedBy
		t := r.UpdatedAt
		s.updatedAt = &t
	}
	s.client = s.buildClient(s.settings)
	return s, nil
}

func (s *Service) githubAPI() string { return s.cfg.GitHubAPI }
func (s *Service) osvAPI() string    { return s.cfg.OSVAPI }

// Current 返回当前设置的副本。
func (s *Service) Current() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.settings
}

// Available 表示这一轮能不能用：总开关开着；无人值守时还要单独开了。
func (s *Service) Available(unattended bool) bool {
	if s == nil {
		return false
	}
	st := s.Current()
	return st.Enabled && (!unattended || st.Unattended)
}

// catalog 返回全部来源（内置 + 管理员加的）和启用情况。管理员加的来源和内置同编号时，用管理员的。
func (s *Service) catalog(st Settings) []SourceView {
	disabled := map[string]bool{}
	for _, id := range st.Disabled {
		disabled[id] = true
	}
	custom := map[string]bool{}
	for _, c := range st.Custom {
		custom[c.ID] = true
	}
	var out []SourceView
	for _, b := range s.cfg.Builtins {
		if custom[b.ID] {
			continue
		}
		out = append(out, s.view(b, !disabled[b.ID]))
	}
	for _, c := range st.Custom {
		c.Custom = true
		out = append(out, s.view(c, !disabled[c.ID]))
	}
	return out
}

func (s *Service) view(src Source, enabled bool) SourceView {
	v := SourceView{Source: src, Enabled: enabled, Hosts: src.hosts(s.cfg.GitHubAPI)}
	if src.GitHub != "" || src.Changelog != "" || src.NotesPage != "" {
		v.Kinds = append(v.Kinds, KindReleases)
	}
	if src.GitHub != "" || (src.Changelog != "" && !strings.Contains(src.Changelog, "{minor}")) {
		v.Kinds = append(v.Kinds, KindVersions)
	}
	if len(src.OSV) > 0 {
		v.Kinds = append(v.Kinds, KindSecurity)
		v.Hosts = append(v.Hosts, hostOf(s.cfg.OSVAPI))
	}
	return v
}

// allowlist 是出站白名单：启用的来源会连的主机。
func (s *Service) allowlist(st Settings) map[string]bool {
	out := map[string]bool{}
	for _, v := range s.catalog(st) {
		if !v.Enabled {
			continue
		}
		for _, h := range v.Hosts {
			out[h] = true
		}
	}
	return out
}

// Enabled 返回启用的来源（工具说明里列出可选的产品）。
func (s *Service) Enabled() []Source {
	var out []Source
	for _, v := range s.catalog(s.Current()) {
		if v.Enabled {
			out = append(out, v.Source)
		}
	}
	return out
}

// View 返回页面上显示的设置。
func (s *Service) View() View {
	s.mu.RLock()
	st, by, at := s.settings, s.updatedBy, s.updatedAt
	s.mu.RUnlock()
	v := View{Settings: st, Sources: s.catalog(st), UpdatedBy: by, UpdatedAt: at}
	if v.Disabled == nil {
		v.Disabled = []string{}
	}
	if v.Custom == nil {
		v.Custom = []Source{}
	}
	for h := range s.allowlist(st) {
		v.Allowlist = append(v.Allowlist, h)
	}
	sortStrings(v.Allowlist)
	return v
}

// Save 校验并保存设置，立即生效。
func (s *Service) Save(ctx context.Context, st Settings, by string) (View, error) {
	if err := s.validate(&st); err != nil {
		return View{}, err
	}
	data, _ := json.Marshal(st)
	now := s.cfg.Now()
	r := appRow{Name: rowName, Value: data, UpdatedBy: by, UpdatedAt: now}
	if err := s.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(&r).Error; err != nil {
		return View{}, fmt.Errorf("保存联网资料设置失败: %w", err)
	}
	client := s.buildClient(st)
	s.mu.Lock()
	s.settings, s.updatedBy, s.updatedAt, s.client = st, by, &now, client
	s.mu.Unlock()
	return s.View(), nil
}

// validate 检查设置：来源编号不重复、地址合法、凭据引用和代理地址的格式。
func (s *Service) validate(st *Settings) error {
	known := map[string]bool{}
	for _, b := range s.cfg.Builtins {
		known[b.ID] = true
	}
	seen := map[string]bool{}
	for i := range st.Custom {
		if err := st.Custom[i].Validate(); err != nil {
			return fmt.Errorf("%w：%v", ErrInvalid, err)
		}
		if seen[st.Custom[i].ID] {
			return fmt.Errorf("%w：来源编号 %s 重复了", ErrInvalid, st.Custom[i].ID)
		}
		seen[st.Custom[i].ID] = true
		st.Custom[i].Custom = false // 存的时候不记这个标记，读出来时再加
	}
	if len(st.Custom) > 50 {
		return fmt.Errorf("%w：自己加的来源最多 50 个", ErrInvalid)
	}
	var disabled []string
	for _, id := range st.Disabled {
		if known[id] || seen[id] {
			disabled = append(disabled, id)
		}
	}
	st.Disabled = disabled
	st.GitHubTokenRef = strings.TrimSpace(st.GitHubTokenRef)
	if st.GitHubTokenRef != "" {
		if err := secretref.Validate(st.GitHubTokenRef); err != nil {
			return fmt.Errorf("%w：GitHub 令牌：%v", ErrInvalid, err)
		}
	}
	st.ProxyURL = strings.TrimSpace(st.ProxyURL)
	if st.ProxyURL != "" {
		u, err := url.Parse(st.ProxyURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("%w：代理地址要写成 http://主机:端口", ErrInvalid)
		}
		if u.User != nil {
			return fmt.Errorf("%w：代理地址里不能带账号密码（要认证的代理请用服务的 HTTPS_PROXY 环境变量）", ErrInvalid)
		}
	}
	return nil
}

// buildClient 按设置建出站客户端（代理、白名单）。
func (s *Service) buildClient(st Settings) *http.Client {
	var proxy *url.URL
	if st.ProxyURL != "" {
		proxy, _ = url.Parse(st.ProxyURL)
	}
	return newHTTPClient(s.cfg.HTTPClient, proxy, func(host string) bool { return s.allowlist(s.Current())[host] })
}

// fetcher 返回这一次查询用的出站器。
func (s *Service) fetcher() *fetcher {
	s.mu.RLock()
	client, st := s.client, s.settings
	s.mu.RUnlock()
	return &fetcher{
		db: s.db, client: client, userAgent: s.cfg.UserAgent, githubAPI: s.cfg.GitHubAPI, now: s.cfg.Now,
		allowed: func(host string) bool { return s.allowlist(st)[host] },
		githubToken: func() string {
			if st.GitHubTokenRef == "" {
				return ""
			}
			tok, err := secretref.Resolve(st.GitHubTokenRef)
			if err != nil {
				return ""
			}
			return strings.TrimSpace(tok)
		},
	}
}

// Find 按编号或别名找启用的来源（不区分大小写）。
func (s *Service) Find(product string) (Source, error) {
	p := strings.ToLower(strings.TrimSpace(product))
	enabled := s.Enabled()
	for _, src := range enabled {
		if src.ID == p {
			return src, nil
		}
	}
	for _, src := range enabled {
		for _, a := range src.Aliases {
			if strings.ToLower(a) == p {
				return src, nil
			}
		}
	}
	return Source{}, fmt.Errorf("%w：%q（可选：%s）", ErrUnknownProduct, product, strings.Join(sortedIDs(enabled), "、"))
}

// Lookup 查一次（给 Agent 工具和设定页的“试查”用）。总开关关着时也能试查（管理员保存前先试），由调用方决定。
func (s *Service) Lookup(ctx context.Context, req Request) (*Result, error) {
	src, err := s.Find(req.Product)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	return s.lookup(ctx, src, req)
}

// Start 每天清一次过期缓存，直到 ctx 被取消。
func (s *Service) Start(ctx context.Context) {
	background.Go(ctx, "清理联网资料缓存", func() {
		t := time.NewTicker(24 * time.Hour)
		defer t.Stop()
		for {
			s.fetcher().purgeExpired(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	})
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return strings.ToLower(u.Host)
	}
	return ""
}

func sortStrings(a []string) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}
