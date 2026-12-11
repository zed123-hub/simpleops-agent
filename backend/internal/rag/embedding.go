package rag

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// 向量模型和重排模型的 HTTP 客户端（见 docs/design/12 3.5 节）。
//
// 向量模型只支持 OpenAI 兼容的 /embeddings 接口（百炼、智谱、硅基流动、OpenAI、Ollama 都可以）；
// 重排模型用通用的 {model, query, documents, top_n} → results[].index/relevance_score 格式
// （百炼的 /compatible-api/v1/reranks、硅基流动的 /v1/rerank 都是这个格式）。
//
// 错误信息里绝不带 key：只返回状态码和对方返回的错误说明。

// EmbedConfig 是调用向量模型需要的信息。
type EmbedConfig struct {
	BaseURL   string
	Model     string
	APIKey    string
	Dims      int // 大于 0 时请求里带 dimensions 参数（支持自定义维度的模型才填）
	BatchSize int // 一次最多送几段
}

// embedClient 调用向量模型。
type embedClient struct {
	cfg  EmbedConfig
	http *http.Client
}

func newEmbedClient(cfg EmbedConfig) *embedClient {
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 10
	}
	return &embedClient{cfg: cfg, http: &http.Client{Timeout: 60 * time.Second}}
}

type embedRequest struct {
	Model          string   `json:"model"`
	Input          []string `json:"input"`
	Dimensions     int      `json:"dimensions,omitempty"`
	EncodingFormat string   `json:"encoding_format"`
}

type embedResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
	Usage struct {
		PromptTokens int `json:"prompt_tokens"`
		TotalTokens  int `json:"total_tokens"`
	} `json:"usage"`
}

// Embed 给一批文字算向量，按 BatchSize 分批请求，返回的向量和输入一一对应。
func (c *embedClient) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += c.cfg.BatchSize {
		end := min(start+c.cfg.BatchSize, len(texts))
		batch, err := c.embedBatch(ctx, texts[start:end])
		if err != nil {
			return nil, err
		}
		out = append(out, batch...)
	}
	return out, nil
}

func (c *embedClient) embedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	body, _ := json.Marshal(embedRequest{Model: c.cfg.Model, Input: texts, Dimensions: c.cfg.Dims, EncodingFormat: "float"})
	var resp embedResponse
	if err := postJSON(ctx, c.http, joinURL(c.cfg.BaseURL, "embeddings"), c.cfg.APIKey, body, &resp); err != nil {
		return nil, fmt.Errorf("向量模型调用失败：%w", err)
	}
	if len(resp.Data) != len(texts) {
		return nil, fmt.Errorf("向量模型返回了 %d 个向量，应该是 %d 个", len(resp.Data), len(texts))
	}
	sort.Slice(resp.Data, func(i, j int) bool { return resp.Data[i].Index < resp.Data[j].Index })
	vectors := make([][]float32, len(texts))
	for i, d := range resp.Data {
		if len(d.Embedding) == 0 {
			return nil, errors.New("向量模型返回了空向量")
		}
		vectors[i] = d.Embedding
	}
	return vectors, nil
}

// RerankConfig 是调用重排模型需要的信息。
type RerankConfig struct {
	URL    string // 完整地址，例如 https://api.siliconflow.cn/v1/rerank
	Model  string
	APIKey string
}

type rerankClient struct {
	cfg  RerankConfig
	http *http.Client
}

func newRerankClient(cfg RerankConfig) *rerankClient {
	return &rerankClient{cfg: cfg, http: &http.Client{Timeout: 30 * time.Second}}
}

type rerankRequest struct {
	Model     string   `json:"model"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
	TopN      int      `json:"top_n"`
}

type rerankResponse struct {
	Results []struct {
		Index          int     `json:"index"`
		RelevanceScore float64 `json:"relevance_score"`
	} `json:"results"`
}

// rerankResult 是重排后的一项：原来的位置和相关度（0～1，只在同一次请求里可比）。
type rerankResult struct {
	Index int
	Score float64
}

// Rerank 按相关度给文档重新排序，返回前 topN 个（按相关度从高到低）。
func (c *rerankClient) Rerank(ctx context.Context, query string, docs []string, topN int) ([]rerankResult, error) {
	body, _ := json.Marshal(rerankRequest{Model: c.cfg.Model, Query: query, Documents: docs, TopN: topN})
	var resp rerankResponse
	if err := postJSON(ctx, c.http, c.cfg.URL, c.cfg.APIKey, body, &resp); err != nil {
		return nil, fmt.Errorf("重排模型调用失败：%w", err)
	}
	out := make([]rerankResult, 0, len(resp.Results))
	for _, r := range resp.Results {
		if r.Index >= 0 && r.Index < len(docs) {
			out = append(out, rerankResult{Index: r.Index, Score: r.RelevanceScore})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if len(out) == 0 {
		return nil, errors.New("重排模型没有返回结果")
	}
	return out, nil
}

// postJSON 发一个 JSON 请求；遇到限流（429）和服务端错误（5xx）时最多再试 2 次。
func postJSON(ctx context.Context, client *http.Client, url, key string, body []byte, out any) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt*attempt) * 2 * time.Second):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("地址不对：%s", url)
		}
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("连不上 %s：%s", hostOf(url), plainNetError(err))
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("HTTP %d：%s", resp.StatusCode, apiErrorText(raw, key))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("HTTP %d：%s", resp.StatusCode, apiErrorText(raw, key))
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return errors.New("返回内容不是预期的格式（请确认接口地址和模型类型）")
		}
		return nil
	}
	return lastErr
}

// apiErrorText 从对方的错误返回里取出说明（OpenAI 风格 {"error":{"message":…}} 或 {"message":…}），
// 并去掉可能出现的 key。
func apiErrorText(raw []byte, key string) string {
	var e struct {
		Error   any    `json:"error"`
		Message string `json:"message"`
	}
	text := strings.TrimSpace(string(raw))
	if json.Unmarshal(raw, &e) == nil {
		switch v := e.Error.(type) {
		case map[string]any:
			if m, ok := v["message"].(string); ok {
				text = m
			}
		case string:
			text = v
		}
		if e.Message != "" {
			text = e.Message
		}
	}
	if key != "" {
		text = strings.ReplaceAll(text, key, "***")
	}
	return truncateRunes(text, 200)
}

// joinURL 拼接口地址，例如 https://api.x.com/v1 + embeddings。
func joinURL(base, suffix string) string {
	return strings.TrimRight(strings.TrimSpace(base), "/") + "/" + suffix
}

func hostOf(url string) string {
	rest := url
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		rest = rest[:i]
	}
	return rest
}

func plainNetError(err error) string {
	msg := err.Error()
	if i := strings.LastIndex(msg, ": "); i >= 0 {
		return msg[i+2:]
	}
	return msg
}

// vectorLiteral 把向量写成 pgvector 的文字形式 [0.1,0.2,…]，在 SQL 里用 ?::vector 转换。
func vectorLiteral(v []float32) string {
	var b strings.Builder
	b.Grow(len(v) * 10)
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%g", x)
	}
	b.WriteByte(']')
	return b.String()
}
