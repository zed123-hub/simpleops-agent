package llm

// 获取模型列表（“添加模型”里的模型版本）：以厂商那边为准，不靠我们每出一个新模型就改代码。
//
//  1. 有 key（或者不需要 key 的本地服务）时先问厂商：GET {接口地址}/models，这是这个 key 实际能用的模型；
//  2. 厂商问不到（没填 key、厂商没有列表接口、出错）时，读社区维护的公开模型目录 models.dev（不用 key，
//     带能不能调用工具、发布时间），按接口地址或厂商找到这一家；
//  3. 两边都取不到时报错，页面上退回内置的几个常用版本（catalog.go），也可以直接手填。
//
// 只把“能用来对话”的模型列在前面、新的在前；向量、语音、画图、重排这类放进 Others，需要时展开看。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// ModelList 是获取模型列表的结果。
type ModelList struct {
	// Source 是列表从哪里来：vendor = 厂商接口（这个 key 实际能用的），catalog = 公开模型目录 models.dev。
	Source string `json:"source"`
	// Models 是能用来对话的模型，新的在前。
	Models []ListedModel `json:"models"`
	// Others 是不能用来对话的模型（向量、语音、画图、重排等）或者目录里标着不能调用工具的模型。
	Others []string `json:"others,omitempty"`
	// VendorError 是厂商列表没取到的原因（改用公开目录时给人看）。
	VendorError string `json:"vendor_error,omitempty"`
}

// ListedModel 是列表里的一个模型。
type ListedModel struct {
	ID string `json:"id"`
	// Name 是公开目录里的显示名（厂商接口一般只给 ID），没有时为空。
	Name string `json:"name,omitempty"`
	// Released 是发布日期（YYYY-MM 或 YYYY-MM-DD），来自公开目录，没有时为空。
	Released string `json:"released,omitempty"`
	// NoTools 为 true 表示公开目录里标着它不支持调用工具：Agent 要调用工具查数据，这种模型基本用不了。
	NoTools bool `json:"no_tools,omitempty"`
}

const (
	sourceVendor  = "vendor"
	sourceCatalog = "catalog"

	// DefaultModelCatalogURL 是公开模型目录的默认地址（社区维护，开源：github.com/sst/models.dev）。
	DefaultModelCatalogURL = "https://models.dev/api.json"
	catalogTTL             = 12 * time.Hour   // 目录多久重新取一次
	catalogRetryAfter      = 10 * time.Minute // 取失败以后多久再试（期间直接用旧的或报上次的错）
	catalogMaxBytes        = 64 << 20         // 目录 JSON 最大多少字节（现在几 MB）
)

// catalogAliases：接口地址对不上目录里任何一家时，按 SimpleOps 的厂商 ID 找目录里的哪一家。
// OpenAI 在目录里没写接口地址，只能这样找；国内几家默认地址是国内站，对应目录里的 -cn。
var catalogAliases = map[string]string{
	"deepseek": "deepseek",
	"qwen":     "alibaba-cn",
	"moonshot": "moonshotai-cn",
	"zhipu":    "zhipuai",
	"openai":   "openai",
}

// nonChatHints：模型名里有这些字的不是对话模型（厂商接口不说模型是干什么的，只能按名字分）。
// 分错了也不要紧：Others 在页面上能展开，点一下照样能填。
var nonChatHints = []string{
	"embed", "rerank", "tts", "whisper", "transcribe", "speech", "audio", "realtime",
	"dall-e", "image", "cogview", "cogvideo", "video", "sora", "wanx", "flux", "stable-diffusion",
	"moderation", "paraformer", "sambert", "cosyvoice", "asr", "ocr", "babbage", "davinci",
}

// ListModels 获取可以选的模型版本，见文件开头。
func (s *Service) ListModels(ctx context.Context, req Request) (*ModelList, error) {
	provider, ok := FindProvider(strings.TrimSpace(req.Provider))
	if !ok {
		return nil, fmt.Errorf("不认识的模型厂商 %q", req.Provider)
	}
	if provider.ID == ProviderDemo {
		return &ModelList{Source: sourceVendor, Models: []ListedModel{{ID: "demo"}}}, nil
	}
	baseURL := normalizeBaseURL(req.BaseURL)
	if baseURL == "" {
		baseURL = normalizeBaseURL(provider.BaseURL)
	}
	if !validBaseURL(baseURL) {
		return nil, errors.New("请填写正确的接口地址，例如 https://api.deepseek.com")
	}

	// ① 厂商接口。key 的沿用规则和测试连接一样：只沿用“接口地址相同”的已保存 key。
	apiKey := strings.TrimSpace(req.APIKey)
	if apiKey == "" {
		if key, _, ok := s.reusableKey(baseURL, req.ProfileID); ok {
			apiKey = key
		}
	}
	var vendorErr error
	if apiKey == "" && provider.NeedsKey {
		vendorErr = errors.New("还没有填 API Key")
	} else {
		ids, err := fetchVendorModels(ctx, baseURL, apiKey)
		if err == nil && len(ids) > 0 {
			return s.vendorList(ids, provider, baseURL), nil
		}
		vendorErr = err
		if err == nil {
			vendorErr = errors.New("厂商没有返回任何模型")
		}
	}

	// ② 公开模型目录。本地服务（Ollama 等）只能问它自己装了什么，目录帮不上。
	if provider.Local {
		return nil, vendorErr
	}
	entry, err := s.catalog().provider(ctx, baseURL, provider.ID)
	if err != nil {
		return nil, fmt.Errorf("%s；公开模型目录也没取到：%s", vendorErr.Error(), err.Error())
	}
	list := catalogList(entry)
	list.VendorError = vendorErr.Error()
	if len(list.Models) == 0 && len(list.Others) == 0 {
		return nil, fmt.Errorf("%s；公开模型目录里这一家没有模型", vendorErr.Error())
	}
	return list, nil
}

// vendorList 把厂商返回的模型名分成“能对话的 / 其它”，并用已经取到的公开目录补上显示名和发布日期（不为此等待）。
func (s *Service) vendorList(ids []vendorModel, provider Provider, baseURL string) *ModelList {
	entry := s.catalog().cached(baseURL, provider.ID) // 可能为 nil：还没取过目录，或者目录里没有这一家
	list := &ModelList{Source: sourceVendor}
	for _, m := range ids {
		if looksNonChat(m.ID) {
			list.Others = append(list.Others, m.ID)
			continue
		}
		item := ListedModel{ID: m.ID}
		if entry != nil {
			if info, ok := entry.Models[m.ID]; ok {
				item.Name, item.Released, item.NoTools = info.Name, info.ReleaseDate, !info.ToolCall
			}
		}
		list.Models = append(list.Models, item)
	}
	created := map[string]int64{}
	for _, m := range ids {
		created[m.ID] = m.Created
	}
	sortModels(list.Models, created, false)
	sort.Strings(list.Others)
	return list
}

// catalogList 把目录里这一家的模型分成“能对话、能调用工具的 / 其它”，已经下线的不列。
func catalogList(entry *catalogProvider) *ModelList {
	list := &ModelList{Source: sourceCatalog}
	for id, m := range entry.Models {
		if id == "" || m.Status == "deprecated" {
			continue
		}
		if m.Type != "" || !m.ToolCall || !m.textOut() {
			list.Others = append(list.Others, id)
			continue
		}
		list.Models = append(list.Models, ListedModel{ID: id, Name: m.Name, Released: m.ReleaseDate})
	}
	sortModels(list.Models, nil, true)
	sort.Strings(list.Others)
	return list
}

// sortModels 新的在前：厂商给了创建时间按创建时间；byRelease 时（公开目录，每个都有发布日期）按发布日期；
// 其余按名字里的版本号从大到小。厂商列表不按目录里的日期排：刚出的模型目录里往往还没有，按日期会排到最后。
// 目录里标着不能调用工具的放到最后。
func sortModels(models []ListedModel, created map[string]int64, byRelease bool) {
	sort.SliceStable(models, func(i, j int) bool {
		a, b := models[i], models[j]
		if a.NoTools != b.NoTools {
			return !a.NoTools
		}
		if ca, cb := created[a.ID], created[b.ID]; ca != cb {
			return ca > cb
		}
		if byRelease && a.Released != b.Released {
			return a.Released > b.Released // YYYY-MM 和 YYYY-MM-DD 按字符串比就是按时间比
		}
		return naturalLess(b.ID, a.ID)
	})
}

// naturalLess 按“数字当数字比”的顺序比较名字：glm-5.10 排在 glm-5.9 后面。
func naturalLess(a, b string) bool {
	for a != "" && b != "" {
		da, db := leadingDigits(a), leadingDigits(b)
		if da != "" && db != "" {
			na, nb := strings.TrimLeft(da, "0"), strings.TrimLeft(db, "0")
			if len(na) != len(nb) {
				return len(na) < len(nb)
			}
			if na != nb {
				return na < nb
			}
			a, b = a[len(da):], b[len(db):]
			continue
		}
		if a[0] != b[0] {
			return a[0] < b[0]
		}
		a, b = a[1:], b[1:]
	}
	return len(a) < len(b)
}

func leadingDigits(s string) string {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return s[:i]
}

func looksNonChat(id string) bool {
	lower := strings.ToLower(id)
	for _, hint := range nonChatHints {
		if strings.Contains(lower, hint) {
			return true
		}
	}
	return false
}

// ---- 厂商接口 ----

type vendorModel struct {
	ID      string
	Created int64 // 厂商给的创建时间（Unix 秒），没给时为 0
}

// fetchVendorModels 调用厂商的 GET {baseURL}/models（兼容 OpenAI 的接口大多有）。
func fetchVendorModels(ctx context.Context, baseURL, apiKey string) ([]vendorModel, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/models", nil)
	if err != nil {
		return nil, err
	}
	if apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("请求厂商的模型列表失败：%s", redact(err.Error(), apiKey))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("厂商的模型列表接口返回 HTTP %d（key 不对，或者这家没有模型列表接口）", resp.StatusCode)
	}
	var body struct {
		Data []struct {
			ID      string `json:"id"`
			Created int64  `json:"created"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("解析厂商的模型列表失败：%w", err)
	}
	out := make([]vendorModel, 0, len(body.Data))
	seen := map[string]bool{}
	for _, item := range body.Data {
		if item.ID != "" && !seen[item.ID] {
			seen[item.ID] = true
			out = append(out, vendorModel{ID: item.ID, Created: item.Created})
		}
	}
	return out, nil
}

// ---- 公开模型目录（models.dev） ----

// catalogProvider 是目录里的一家（只取用得到的字段）。
type catalogProvider struct {
	API    string                  `json:"api"` // 兼容 OpenAI 的接口地址，有的没写
	Models map[string]catalogModel `json:"models"`
}

type catalogModel struct {
	Name        string `json:"name"`
	Type        string `json:"type"` // 特殊用途的模型（例如 decision），空表示普通模型
	ToolCall    bool   `json:"tool_call"`
	ReleaseDate string `json:"release_date"`
	Status      string `json:"status"` // deprecated = 厂商已经下线
	Modalities  struct {
		Output []string `json:"output"`
	} `json:"modalities"`
}

// textOut 是不是能输出文字（没写 modalities 时当作能）。
func (m catalogModel) textOut() bool {
	if len(m.Modalities.Output) == 0 {
		return true
	}
	for _, o := range m.Modalities.Output {
		if o == "text" {
			return true
		}
	}
	return false
}

// modelCatalog 缓存公开模型目录：取一次用 12 小时；取失败 10 分钟内不再试。
type modelCatalog struct {
	url    string
	client *http.Client

	mu        sync.Mutex
	data      map[string]catalogProvider
	fetchedAt time.Time
	failedAt  time.Time
	lastErr   error
	fetching  bool // 后台正在取（vendorList 触发的），避免重复取
}

func (s *Service) catalog() *modelCatalog {
	s.catalogOnce.Do(func() {
		url := DefaultModelCatalogURL
		if s.cfg != nil {
			url = s.cfg.ModelCatalogURL()
		}
		s.modelCatalog = &modelCatalog{url: url, client: &http.Client{Timeout: 30 * time.Second}}
	})
	return s.modelCatalog
}

// provider 找到接口地址或厂商对应的那一家，目录过期或还没取过时先取（最多等 30 秒）。
func (c *modelCatalog) provider(ctx context.Context, baseURL, providerID string) (*catalogProvider, error) {
	if c.url == "" {
		return nil, errors.New("服务配置里关掉了（model.catalog_url: off）")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.data == nil || time.Since(c.fetchedAt) > catalogTTL {
		if c.lastErr != nil && time.Since(c.failedAt) < catalogRetryAfter {
			if c.data == nil {
				return nil, c.lastErr
			}
		} else if data, err := c.fetch(ctx); err != nil {
			c.lastErr, c.failedAt = err, time.Now()
			if c.data == nil {
				return nil, err
			}
			log.Printf("公开模型目录：重新获取失败，继续用 %s 取到的：%v", c.fetchedAt.Format(time.DateTime), err)
		} else {
			c.data, c.fetchedAt, c.lastErr = data, time.Now(), nil
		}
	}
	if entry := c.find(baseURL, providerID); entry != nil {
		return entry, nil
	}
	return nil, errors.New("目录里没有这个接口地址对应的厂商")
}

// cached 只看已经取到的目录，不等待；目录过期或还没取过时在后台取一次，下次就有了。
func (c *modelCatalog) cached(baseURL, providerID string) *catalogProvider {
	if c.url == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	stale := c.data == nil || time.Since(c.fetchedAt) > catalogTTL
	if stale && !c.fetching && (c.lastErr == nil || time.Since(c.failedAt) >= catalogRetryAfter) {
		c.fetching = true
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			data, err := c.fetch(ctx)
			c.mu.Lock()
			defer c.mu.Unlock()
			c.fetching = false
			if err != nil {
				c.lastErr, c.failedAt = err, time.Now()
				return
			}
			c.data, c.fetchedAt, c.lastErr = data, time.Now(), nil
		}()
	}
	return c.find(baseURL, providerID)
}

// find 先按接口地址对（用户改了地址、或者用“其它”接入目录里有的服务时也能找到），对不上再按厂商 ID。调用方持有锁。
func (c *modelCatalog) find(baseURL, providerID string) *catalogProvider {
	if c.data == nil {
		return nil
	}
	for _, p := range c.data {
		if p.API != "" && normalizeBaseURL(p.API) == baseURL {
			return &p
		}
	}
	if id, ok := catalogAliases[providerID]; ok {
		if p, ok := c.data[id]; ok {
			return &p
		}
	}
	return nil
}

// fetch 下载并解析整个目录。不持有锁也能调用（只读 url、client）。
func (c *modelCatalog) fetch(ctx context.Context) (map[string]catalogProvider, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连不上 %s（内网连不了外网时可以在服务配置里设 model.catalog_url: off）", c.url)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s 返回 HTTP %d", c.url, resp.StatusCode)
	}
	var data map[string]catalogProvider
	if err := json.NewDecoder(io.LimitReader(resp.Body, catalogMaxBytes)).Decode(&data); err != nil {
		return nil, fmt.Errorf("解析公开模型目录失败：%w", err)
	}
	return data, nil
}
