package vendordocs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 出站请求：只连白名单上的主机、只用 https、不带 Cookie；GitHub 令牌（可选）只发给 GitHub 接口。
// 取回的内容按地址缓存在数据库里（vendor_doc_cache），有效期内不再出站。

// maxBody 是一次最多读的字节数（Kubernetes 一个小版本的变更记录约 1～2MB）。
const maxBody = 4 << 20

// 缓存有效期：版本列表和变更记录 6 小时（会出新版本），某个版本的发布说明页 7 天（发出来就不太改），漏洞 12 小时。
const (
	ttlList     = 6 * time.Hour
	ttlPage     = 7 * 24 * time.Hour
	ttlSecurity = 12 * time.Hour
	ttlMissing  = 6 * time.Hour // 404 也缓存，免得反复去问不存在的版本页
)

// ErrNotAllowed 表示要连的主机不在白名单上（或者不是 https）。
var ErrNotAllowed = errors.New("这个地址不在官方来源白名单上")

// cacheRow 是 vendor_doc_cache 的一行。
type cacheRow struct {
	Key       string `gorm:"primaryKey"`
	URL       string
	Status    int
	ETag      string `gorm:"column:etag"`
	Body      string
	FetchedAt time.Time
	ExpiresAt time.Time
}

func (cacheRow) TableName() string { return "vendor_doc_cache" }

// response 是一次取回的结果。
type response struct {
	URL     string
	Status  int
	Body    []byte
	Cached  bool      // 来自缓存（没有出站）
	Fetched time.Time // 实际从官方取回的时间
}

// fetcher 负责出站和缓存。
type fetcher struct {
	db          *gorm.DB
	client      *http.Client
	userAgent   string
	githubAPI   string
	githubToken func() string // 为空或返回空时不带令牌
	allowed     func(host string) bool
	now         func() time.Time
}

// newHTTPClient 创建出站用的客户端：跳转也要在白名单里、最多 5 次；proxy 为空时按环境变量 HTTPS_PROXY。
func newHTTPClient(base *http.Client, proxy *url.URL, allowed func(string) bool) *http.Client {
	c := &http.Client{Timeout: 20 * time.Second}
	if base != nil {
		cp := *base
		c = &cp
	} else {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		if proxy != nil {
			tr.Proxy = http.ProxyURL(proxy)
		}
		c.Transport = tr
	}
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("跳转次数太多")
		}
		if err := checkAllowed(req.URL, allowed); err != nil {
			return fmt.Errorf("跳转到 %s：%w", req.URL.Host, err)
		}
		// 跳到别的主机时不带 GitHub 令牌
		if req.URL.Host != via[0].URL.Host {
			req.Header.Del("Authorization")
		}
		return nil
	}
	c.Jar = nil
	return c
}

// checkAllowed 检查地址：https + 主机在白名单上。
func checkAllowed(u *url.URL, allowed func(string) bool) error {
	if u.Scheme != "https" || u.User != nil || !allowed(strings.ToLower(u.Host)) {
		return ErrNotAllowed
	}
	return nil
}

// get 取一个地址（先看缓存）。404 不算错误，Status 照实返回。
func (f *fetcher) get(ctx context.Context, rawURL string, ttl time.Duration) (*response, error) {
	return f.do(ctx, http.MethodGet, rawURL, nil, ttl)
}

// do 发一个请求。只有漏洞库查询用 POST（请求体由程序拼：包名 + 版本号，不含别的内容）。
func (f *fetcher) do(ctx context.Context, method, rawURL string, body []byte, ttl time.Duration) (*response, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("地址不对：%w", err)
	}
	if err := checkAllowed(u, f.allowed); err != nil {
		return nil, fmt.Errorf("%s：%w", u.Host, err)
	}
	key := method + " " + rawURL
	if len(body) > 0 {
		sum := sha256.Sum256(body)
		key += " " + hex.EncodeToString(sum[:8])
	}
	now := f.now()
	var cached cacheRow
	hit := f.db.WithContext(ctx).Where("key = ?", key).Limit(1).Find(&cached).RowsAffected > 0
	if hit && cached.ExpiresAt.After(now) {
		return &response{URL: rawURL, Status: cached.Status, Body: []byte(cached.Body), Cached: true, Fetched: cached.FetchedAt}, nil
	}

	req, err := http.NewRequestWithContext(ctx, method, rawURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", f.userAgent)
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if f.isGitHubAPI(u) {
		req.Header.Set("Accept", "application/vnd.github+json")
		if f.githubToken != nil {
			if tok := f.githubToken(); tok != "" {
				req.Header.Set("Authorization", "Bearer "+tok)
			}
		}
	}
	if hit && cached.ETag != "" && cached.Status == http.StatusOK {
		req.Header.Set("If-None-Match", cached.ETag)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err // 不带完整地址，地址在证据里另有记录
		}
		return nil, fmt.Errorf("连不上 %s：%v", u.Host, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified && hit {
		f.db.WithContext(ctx).Model(&cacheRow{}).Where("key = ?", key).
			Updates(map[string]any{"fetched_at": now, "expires_at": now.Add(ttl)})
		return &response{URL: rawURL, Status: cached.Status, Body: []byte(cached.Body), Fetched: now}, nil
	}
	if f.isGitHubAPI(u) && (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) &&
		resp.Header.Get("X-RateLimit-Remaining") == "0" {
		msg := "GitHub 接口这一小时的次数用完了（不带令牌每小时 60 次）"
		if reset := resp.Header.Get("X-RateLimit-Reset"); reset != "" {
			msg += "，过一会儿再查，或在设定里配一个 GitHub 只读令牌"
		}
		return nil, errors.New(msg)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("读 %s 的内容失败：%v", u.Host, err)
	}
	if len(data) > maxBody {
		data = data[:maxBody]
	}
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		ttl = ttlMissing
		data = nil
	default:
		return nil, fmt.Errorf("%s 返回 HTTP %d", u.Host, resp.StatusCode)
	}
	row := cacheRow{
		Key: key, URL: rawURL, Status: resp.StatusCode, ETag: resp.Header.Get("ETag"),
		Body: strings.ToValidUTF8(string(data), ""), FetchedAt: now, ExpiresAt: now.Add(ttl),
	}
	f.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(&row)
	return &response{URL: rawURL, Status: resp.StatusCode, Body: data, Fetched: now}, nil
}

func (f *fetcher) isGitHubAPI(u *url.URL) bool {
	base, err := url.Parse(f.githubAPI)
	return err == nil && strings.EqualFold(u.Host, base.Host)
}

// purgeExpired 删掉过期一天以上的缓存（服务里每天调一次）。
func (f *fetcher) purgeExpired(ctx context.Context) {
	f.db.WithContext(ctx).Where("expires_at < ?", f.now().Add(-24*time.Hour)).Delete(&cacheRow{})
}
