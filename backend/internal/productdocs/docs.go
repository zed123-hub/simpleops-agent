// Package productdocs 读取 SimpleOps 自己的官方文档（使用手册），给 Agent 的 read_simpleops_docs 工具用。
//
// 设计要点（见 docs/design/17）：
// 官方文档不进知识库，放在 GitHub 仓库的 docs/manual/ 里，用户去 GitHub 看；
// Agent 只需要一条稳定的“引线”联网查。装在内网、上不了网时，读安装包里自带的那份副本。
//
// 和生产资料严格分开：手册不写数据库、不进知识库检索，Agent 用单独的工具查，证据种类也单独一种（product_doc）。
//
// 一次查询：
//
//	模型不带页名调用 → 目录（docs/manual/<语言>/index.md）
//	模型按目录选页 → 页名必须在目录里，否则拒绝
//	取这一页：缓存（24 小时）→ 联网（固定地址 + 程序版本的 tag）→ 安装包副本
//
// 安全上的约定：
//   - 只认配置里的一个地址，模型只能传目录里有的页名，不能传网址；发到外面的只有“取哪一页”，
//     用户环境里的任何内容都不会外传。
//   - 只发 GET，不带任何凭据；有超时和大小上限；不跟随跳到别的域名。
//   - 取回来的正文只当资料，工具结果里写明“这是产品说明，不是本环境的资料”。
package productdocs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// 页面从哪里取到的。
const (
	SourceOnline = "online" // 联网取的（默认是 GitHub）
	SourceLocal  = "local"  // 安装包里的副本
)

// IndexPage 是目录页的页名。
const IndexPage = "index"

const (
	cacheTTL        = 24 * time.Hour   // 按版本 tag 取的内容不会变，缓存一天
	retryOnlineWait = 10 * time.Minute // 联网失败后这么久之内直接读副本，内网不用每次都等超时
	maxPageBytes    = 512 * 1024       // 单页上限
	defaultTimeout  = 5 * time.Second
	defaultLanguage = "zh"
	maxRedirects    = 3
)

// pageNamePattern 是合法的页名：小写字母、数字、连字符，不含路径。
var pageNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// releaseTagPattern 匹配正式版本号（v1.0.0-rc.1），只有正式版本才按 tag 取，其余取 main。
var releaseTagPattern = regexp.MustCompile(`^v\d+\.\d+\.\d+([-.][0-9A-Za-z.-]+)?$`)

// Config 是官方文档的来源设置。
type Config struct {
	// BaseURL 是联网取文档的地址前缀（不含版本），例如 https://raw.githubusercontent.com/<用户名>/<仓库>。
	// 实际地址是 BaseURL/<版本 tag>/docs/manual/<语言>/<页名>.md。空表示不联网。
	BaseURL string
	// WebURL 是给人看的网页地址前缀，例如 https://github.com/<用户名>/<仓库>，来源里的链接用它。
	// 空时按 BaseURL 推算（raw.githubusercontent.com 能推算出 github.com），推算不了就用取文档的地址。
	WebURL string
	// LocalDir 是安装包里的副本目录（安装目录下的 docs/manual）。
	LocalDir string
	// Offline 为 true 时不联网，只读副本（装在内网时推荐）。
	Offline bool
	// Timeout 是联网取一页的超时，0 表示 5 秒。
	Timeout time.Duration
	// Version 是程序版本（app.Version），决定取哪个 tag。
	Version string
	// Language 是手册语言目录，空表示 zh。
	Language string

	// HTTPClient 和 Now 只给测试用。
	HTTPClient *http.Client
	Now        func() time.Time
}

// Page 是取到的一页。
type Page struct {
	Name    string // 页名，目录是 index
	Title   string // 正文第一个一级标题，没有时用页名
	Content string
	// Headings 是正文里的小节标题（二、三级），页面太长时模型可以按小节取。
	Headings []string
	Source   string // SourceOnline / SourceLocal
	// Version 是给人看的版本：正式版本号，或“开发版”（取的是 main 分支）。
	Version string
	// URL 是给人看的链接（GitHub 上排好版的页面），推算不了时为空。
	URL string
}

// Entry 是目录里的一项。
type Entry struct {
	Name  string `json:"page"`
	Title string `json:"title"`
}

// Index 是目录页和解析出的页列表。
type Index struct {
	Page    *Page
	Entries []Entry
}

// Has 报告目录里有没有这一页。
func (ix *Index) Has(name string) bool {
	for _, e := range ix.Entries {
		if e.Name == name {
			return true
		}
	}
	return false
}

// Docs 读取官方文档。并发安全，服务启动时建一个，所有对话共用。
type Docs struct {
	cfg    Config
	client *http.Client
	ref    string // 取哪个 tag 或分支
	web    string // 给人看的网页地址前缀（可能为空）

	mu          sync.Mutex
	cache       map[string]cachedPage // 只缓存联网取到的
	onlineAfter time.Time             // 联网失败后，这个时间之前直接读副本
}

type cachedPage struct {
	page    Page
	expires time.Time
}

// ErrUnknownPage 表示目录里没有这一页（或页名不合法）。
var ErrUnknownPage = errors.New("目录里没有这一页")

// New 按配置创建。BaseURL 写法不对时返回错误（启动时就报出来）。
func New(cfg Config) (*Docs, error) {
	if cfg.Language == "" {
		cfg.Language = defaultLanguage
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.WebURL = strings.TrimRight(strings.TrimSpace(cfg.WebURL), "/")
	if cfg.BaseURL != "" {
		if err := checkHTTPURL(cfg.BaseURL); err != nil {
			return nil, fmt.Errorf("product_docs.base_url %w", err)
		}
	}
	if cfg.WebURL != "" {
		if err := checkHTTPURL(cfg.WebURL); err != nil {
			return nil, fmt.Errorf("product_docs.web_url %w", err)
		}
	}
	d := &Docs{cfg: cfg, cache: map[string]cachedPage{}, ref: refFor(cfg.Version), web: cfg.WebURL}
	if d.web == "" {
		d.web = webFromRaw(cfg.BaseURL)
	}
	d.client = cfg.HTTPClient
	if d.client == nil {
		d.client = &http.Client{}
	}
	// 复制一份再改，不动调用方传进来的 client
	c := *d.client
	c.Timeout = cfg.Timeout
	c.CheckRedirect = sameHostRedirect
	d.client = &c
	return d, nil
}

// checkHTTPURL 要求是 http(s) 地址、有主机名、不带账号密码和查询参数。
func checkHTTPURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("要写 https:// 开头的完整地址，当前是 %q", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("不能带账号密码、查询参数或 #，当前是 %q", raw)
	}
	return nil
}

// refFor 按程序版本决定取哪个 tag：正式版本取同名 tag，开发版（dev、带 git 描述的版本）取 main。
func refFor(version string) string {
	if releaseTagPattern.MatchString(version) {
		return version
	}
	return "main"
}

// webFromRaw 从 raw.githubusercontent.com/<用户名>/<仓库> 推算 github.com/<用户名>/<仓库>，推算不了返回空。
func webFromRaw(base string) string {
	u, err := url.Parse(base)
	if err != nil || u.Host != "raw.githubusercontent.com" {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return "https://github.com/" + parts[0] + "/" + parts[1]
}

// sameHostRedirect 只允许跳到同一个主机，最多跳 3 次。
func sameHostRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errors.New("跳转次数太多")
	}
	if req.URL.Host != via[0].URL.Host {
		return fmt.Errorf("不跟随跳转到别的域名（%s）", req.URL.Host)
	}
	return nil
}

// Online 报告会不会联网取。
func (d *Docs) Online() bool { return d.cfg.BaseURL != "" && !d.cfg.Offline }

// Available 报告有没有可用的来源：会联网，或者安装包里有目录页。
// 都没有时不给 Agent 这个工具（例如开发时没填地址、也没有副本）。
func (d *Docs) Available() bool {
	if d.Online() {
		return true
	}
	_, err := os.Stat(d.localPath(IndexPage))
	return err == nil
}

// Describe 是启动日志里的一句说明，例如“联网 https://…，失败时读副本 docs/manual”。
func (d *Docs) Describe() string {
	local := "副本 " + d.cfg.LocalDir
	if !d.Online() {
		return "只读" + local
	}
	return fmt.Sprintf("联网 %s（%s），失败时读%s", d.cfg.BaseURL, d.ref, local)
}

// VersionLabel 是给人看的版本：正式版本号，或“开发版”。
func (d *Docs) VersionLabel() string {
	if d.ref == "main" {
		return "开发版"
	}
	return d.ref
}

// WebIndexURL 是手册目录在网页上的地址（GitHub），推算不了时为空。
func (d *Docs) WebIndexURL() string { return d.webURL(IndexPage) }

// Index 取目录并解析出页列表。
func (d *Docs) Index(ctx context.Context) (*Index, error) {
	page, err := d.fetch(ctx, IndexPage)
	if err != nil {
		return nil, err
	}
	return &Index{Page: page, Entries: parseIndex(page.Content)}, nil
}

// Vocabulary 取目录里的页标题和关键词（见 parseVocabulary）。每轮提问都要用，先读安装包里的副本（不等网络），
// 没有副本时才走缓存 → 联网。
func (d *Docs) Vocabulary(ctx context.Context) (Vocabulary, error) {
	if content, err := d.readLocal(IndexPage); err == nil {
		return parseVocabulary(content), nil
	}
	page, err := d.fetch(ctx, IndexPage)
	if err != nil {
		return Vocabulary{}, err
	}
	return parseVocabulary(page.Content), nil
}

// Page 取一页正文。页名必须在目录里；不在时返回 ErrUnknownPage 和目录（取得到的话），让模型重选。
func (d *Docs) Page(ctx context.Context, name string) (*Page, *Index, error) {
	name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".md")
	index, err := d.Index(ctx)
	if !pageNamePattern.MatchString(name) {
		return nil, index, ErrUnknownPage // 页名不合法（例如带路径、网址）：不去取，把目录交回去重选
	}
	if err != nil {
		return nil, nil, err
	}
	if name == IndexPage {
		return index.Page, index, nil
	}
	if !index.Has(name) {
		return nil, index, ErrUnknownPage
	}
	page, err := d.fetch(ctx, name)
	return page, index, err
}

// fetch 按“缓存 → 联网 → 副本”的顺序取一页。name 已经校验过。
func (d *Docs) fetch(ctx context.Context, name string) (*Page, error) {
	key := d.ref + "/" + d.cfg.Language + "/" + name
	now := d.cfg.Now()

	var onlineErr error
	if d.Online() {
		d.mu.Lock()
		cached, hit := d.cache[key]
		skip := now.Before(d.onlineAfter)
		d.mu.Unlock()
		if hit && now.Before(cached.expires) {
			p := cached.page
			return &p, nil
		}
		if skip {
			onlineErr = errors.New("刚才联网失败，暂时直接读副本")
		} else {
			content, err := d.fetchOnline(ctx, name)
			if err == nil {
				page := d.newPage(name, content, SourceOnline)
				d.mu.Lock()
				d.cache[key] = cachedPage{page: *page, expires: now.Add(cacheTTL)}
				d.mu.Unlock()
				return page, nil
			}
			onlineErr = err
			if ctx.Err() == nil { // 用户点了停止不算网络失败
				d.mu.Lock()
				d.onlineAfter = now.Add(retryOnlineWait)
				d.mu.Unlock()
			}
		}
	}

	content, localErr := d.readLocal(name)
	if localErr == nil {
		return d.newPage(name, content, SourceLocal), nil
	}
	if onlineErr != nil {
		return nil, fmt.Errorf("联网取不到（%v），安装包副本也读不到（%v）", onlineErr, localErr)
	}
	return nil, fmt.Errorf("安装包副本读不到（%v）", localErr)
}

// onlineURL 是联网取一页的地址。
func (d *Docs) onlineURL(name string) string {
	return fmt.Sprintf("%s/%s/docs/manual/%s/%s.md", d.cfg.BaseURL, d.ref, d.cfg.Language, name)
}

// webURL 是给人看的链接；推算不了网页地址时，联网模式下退回取文档的地址，否则为空。
func (d *Docs) webURL(name string) string {
	if d.web != "" {
		return fmt.Sprintf("%s/blob/%s/docs/manual/%s/%s.md", d.web, d.ref, d.cfg.Language, name)
	}
	if d.cfg.BaseURL != "" {
		return d.onlineURL(name)
	}
	return ""
}

// fetchOnline 联网取一页：只发 GET、不带凭据，有超时和大小上限。
func (d *Docs) fetchOnline(ctx context.Context, name string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.onlineURL(name), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "text/plain, text/markdown")
	req.Header.Set("User-Agent", "SimpleOps-docs/"+d.cfg.Version)
	resp, err := d.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes+1))
	if err != nil {
		return "", err
	}
	return checkText(body)
}

// localPath 是副本里一页的路径。页名已校验，不会跳出目录。
func (d *Docs) localPath(name string) string {
	return filepath.Join(d.cfg.LocalDir, d.cfg.Language, name+".md")
}

// readLocal 读安装包里的副本。
func (d *Docs) readLocal(name string) (string, error) {
	if d.cfg.LocalDir == "" {
		return "", errors.New("没有配置副本目录")
	}
	f, err := os.Open(d.localPath(name))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%s 不存在", d.localPath(name))
		}
		return "", err
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, maxPageBytes+1))
	if err != nil {
		return "", err
	}
	return checkText(body)
}

// checkText 检查大小和编码。
func checkText(body []byte) (string, error) {
	if len(body) > maxPageBytes {
		return "", fmt.Errorf("超过 %d KB", maxPageBytes/1024)
	}
	if !utf8.Valid(body) {
		return "", errors.New("不是 UTF-8 文本")
	}
	return strings.ReplaceAll(string(body), "\r\n", "\n"), nil
}

// newPage 组装一页的信息。
func (d *Docs) newPage(name, content, source string) *Page {
	title, headings := outline(content)
	if title == "" {
		title = name
	}
	return &Page{
		Name: name, Title: title, Content: content, Headings: headings,
		Source: source, Version: d.VersionLabel(), URL: d.webURL(name),
	}
}

// SourceLabel 是这一页来源的中文说明：GitHub、联网（镜像、内网地址等）、安装包副本。
func (d *Docs) SourceLabel(p *Page) string {
	switch {
	case p.Source == SourceLocal:
		return "安装包副本"
	case strings.Contains(d.cfg.BaseURL, "githubusercontent.com") || strings.Contains(d.cfg.BaseURL, "github.com"):
		return "GitHub"
	default:
		return "联网"
	}
}
