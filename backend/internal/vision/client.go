package vision

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Config 是调用图片理解模型需要的信息。
type Config struct {
	BaseURL string // OpenAI 兼容接口的地址，例如 https://api.deepseek.com
	Model   string
	APIKey  string // 本机 Ollama 等可以为空
	// RawBase64 为 true 时 image_url.url 只填 base64，不带 data:image/...;base64, 前缀（智谱文档的写法）。
	RawBase64 bool
	// Extra 是请求体里额外的字段（例如关掉思考模式：识别图片不需要长篇推理，开着又慢又贵）。
	Extra map[string]any
}

// Result 是一张图片的识别结果。
type Result struct {
	Text         string // 整理过的文字（Normalize）
	InputTokens  int
	OutputTokens int
	Latency      time.Duration
}

// Client 调用图片理解模型。
type Client struct {
	cfg  Config
	http *http.Client
	// waits 是遇到限流（429）、服务端出错（5xx）时每次重试前等多久；测试时可以改短。
	waits []time.Duration
}

// NewClient 创建客户端。
func NewClient(cfg Config) *Client {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	return &Client{
		cfg:   cfg,
		http:  &http.Client{Timeout: 3 * time.Minute}, // 扫描页文字多，输出要一会儿
		waits: []time.Duration{3 * time.Second, 8 * time.Second, 20 * time.Second},
	}
}

type contentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageURL `json:"image_url,omitempty"`
}

type imageURL struct {
	URL string `json:"url"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content any `json:"content"` // 一般是字符串，个别接口返回 [{type:text,text:…}]
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

// Describe 识别一张图片。hint 是图片的来历（“来自《值班手册》第 3 页；原文说明：网络拓扑”），可以为空。
func (c *Client) Describe(ctx context.Context, img *Image, hint string) (*Result, error) {
	if img == nil || len(img.Data) == 0 {
		return nil, errors.New("没有图片")
	}
	encoded := base64.StdEncoding.EncodeToString(img.Data)
	if !c.cfg.RawBase64 {
		encoded = "data:" + img.MIME + ";base64," + encoded
	}
	body := map[string]any{
		"model": c.cfg.Model,
		"messages": []chatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: []contentPart{
				{Type: "text", Text: userPrompt(hint)},
				{Type: "image_url", ImageURL: &imageURL{URL: encoded}},
			}},
		},
		"temperature": 0.1,
		"max_tokens":  8192,
		"stream":      false,
	}
	for k, v := range c.cfg.Extra {
		body[k] = v
	}
	raw, _ := json.Marshal(body)

	start := time.Now()
	var resp chatResponse
	if err := c.post(ctx, raw, &resp); err != nil {
		return nil, err
	}
	if len(resp.Choices) == 0 {
		return nil, errors.New("图片理解模型没有返回结果")
	}
	text := Normalize(contentText(resp.Choices[0].Message.Content))
	if text == "" {
		return nil, errors.New("图片理解模型返回了空内容（这个模型可能不支持看图）")
	}
	return &Result{
		Text: text, InputTokens: resp.Usage.PromptTokens, OutputTokens: resp.Usage.CompletionTokens,
		Latency: time.Since(start),
	}, nil
}

// contentText 取出回答的文字（字符串，或 [{type:text,text:…}] 数组）。
func contentText(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case []any:
		var b strings.Builder
		for _, part := range v {
			if m, ok := part.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	}
	return ""
}

// post 发请求；限流（429）和服务端出错（5xx）、连不上时等一会儿重试。错误信息里绝不带 key。
func (c *Client) post(ctx context.Context, body []byte, out any) error {
	endpoint := c.cfg.BaseURL + "/chat/completions"
	var lastErr error
	for attempt := 0; attempt <= len(c.waits); attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(c.waits[attempt-1]):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("接口地址不对：%s", c.cfg.BaseURL)
		}
		req.Header.Set("Content-Type", "application/json")
		if c.cfg.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			lastErr = fmt.Errorf("连不上 %s：%s", hostOf(endpoint), plainNetError(err))
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("图片理解模型暂时不可用（HTTP %d）：%s", resp.StatusCode, apiErrorText(raw, c.cfg.APIKey))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("图片理解模型调用失败（HTTP %d）：%s", resp.StatusCode, apiErrorText(raw, c.cfg.APIKey))
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return errors.New("返回内容不是预期的格式（请确认接口地址是 OpenAI 兼容的 /chat/completions）")
		}
		return nil
	}
	return lastErr
}

// apiErrorText 从对方的错误返回里取出说明，并去掉可能出现的 key。
func apiErrorText(raw []byte, key string) string {
	var e struct {
		Error   any    `json:"error"`
		Message string `json:"message"`
		Msg     string `json:"msg"`
	}
	text := ""
	if json.Unmarshal(raw, &e) == nil {
		switch v := e.Error.(type) {
		case string:
			text = v
		case map[string]any:
			if m, ok := v["message"].(string); ok {
				text = m
			}
		}
		if text == "" {
			text = e.Message
		}
		if text == "" {
			text = e.Msg
		}
	}
	if text == "" {
		text = strings.TrimSpace(string(raw))
	}
	if len([]rune(text)) > 300 {
		text = string([]rune(text)[:300]) + "…"
	}
	if key != "" {
		text = strings.ReplaceAll(text, key, "***")
	}
	if text == "" {
		text = "没有错误说明"
	}
	return text
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

// plainNetError 把网络错误翻译成看得懂的话。
func plainNetError(err error) string {
	var dnsErr *net.DNSError
	var netErr net.Error
	switch {
	case errors.As(err, &dnsErr):
		return "域名解析失败"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "超时"
	case strings.Contains(err.Error(), "connection refused"):
		return "连接被拒绝（服务没启动或端口不对）"
	case strings.Contains(err.Error(), "certificate"):
		return "证书校验失败"
	}
	return "网络错误"
}
