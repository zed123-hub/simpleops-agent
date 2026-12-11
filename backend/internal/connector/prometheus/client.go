// Package prometheus 是 Prometheus 的只读客户端。
//
// 它只做一件事：调用 Prometheus 的 HTTP 查询接口，把结果解析成 Go 结构。
// 它不知道大模型、不知道证据，这些由上层的工具（agent/tools）负责。
//
// 用到的两个官方接口（都是只读的）：
//
//	GET /api/v1/query        —— 某个时间点的值（瞬时查询）
//	GET /api/v1/query_range  —— 一段时间内的变化（区间查询）
//
// https://prometheus.io/docs/prometheus/latest/querying/api/
package prometheus

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Auth 是访问 Prometheus 的认证信息。字段为空表示不需要认证。
type Auth struct {
	Username    string // basic 认证用户名
	Password    string // basic 认证密码
	BearerToken string // bearer 令牌
}

// Client 是一个 Prometheus 实例的客户端。
type Client struct {
	baseURL    string
	auth       Auth
	httpClient *http.Client
}

// NewClient 创建客户端。baseURL 例如 "http://192.0.2.10:9090"。
func NewClient(baseURL string, auth Auth, timeout time.Duration) *Client {
	return &Client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		auth:       auth,
		httpClient: &http.Client{Timeout: timeout},
	}
}

// Sample 是一个数据点：时间 + 数值。
type Sample struct {
	Time  time.Time
	Value float64
}

// Series 是一条时间序列：一组标签 + 若干数据点。瞬时查询每条序列只有一个点。
type Series struct {
	Labels  map[string]string
	Samples []Sample
}

// QueryInstant 查询某个时间点的值。
func (c *Client) QueryInstant(ctx context.Context, promQL string, at time.Time) ([]Series, error) {
	params := url.Values{}
	params.Set("query", promQL)
	params.Set("time", formatTime(at))
	return c.call(ctx, "/api/v1/query", params)
}

// QueryRange 查询一段时间内的变化。step 是采样间隔，例如 60 秒取一个点。
func (c *Client) QueryRange(ctx context.Context, promQL string, start, end time.Time, step time.Duration) ([]Series, error) {
	params := url.Values{}
	params.Set("query", promQL)
	params.Set("start", formatTime(start))
	params.Set("end", formatTime(end))
	params.Set("step", strconv.FormatFloat(step.Seconds(), 'f', -1, 64))
	return c.call(ctx, "/api/v1/query_range", params)
}

// Ping 检查 Prometheus 是否可用（用于预检）。
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.QueryInstant(ctx, "vector(1)", time.Now())
	return err
}

// apiResponse 是 Prometheus 接口返回的 JSON 外壳。
type apiResponse struct {
	Status    string          `json:"status"`
	ErrorType string          `json:"errorType"`
	Error     string          `json:"error"`
	Data      json.RawMessage `json:"data"`
}

// call 发出 HTTP 请求并解析结果。
func (c *Client) call(ctx context.Context, path string, params url.Values) ([]Series, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	switch {
	case c.auth.BearerToken != "":
		req.Header.Set("Authorization", "Bearer "+c.auth.BearerToken)
	case c.auth.Username != "":
		req.SetBasicAuth(c.auth.Username, c.auth.Password)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接 Prometheus 失败: %w", err)
	}
	defer resp.Body.Close()

	// 最多读 8MB，防止异常大的结果撑爆内存。
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("读取 Prometheus 响应失败: %w", err)
	}

	var parsed apiResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("Prometheus 返回了无法解析的内容（HTTP %d）", resp.StatusCode)
	}
	if parsed.Status != "success" {
		return nil, fmt.Errorf("Prometheus 查询失败（%s）: %s", parsed.ErrorType, parsed.Error)
	}
	return parseData(parsed.Data)
}

// parseData 解析 data 字段。Prometheus 有四种结果类型：
// vector（多条序列各一个点）、matrix（多条序列各多个点）、scalar（一个数）、string。
func parseData(raw json.RawMessage) ([]Series, error) {
	var data struct {
		ResultType string          `json:"resultType"`
		Result     json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}

	switch data.ResultType {
	case "vector":
		var items []struct {
			Metric map[string]string `json:"metric"`
			Value  [2]any            `json:"value"`
		}
		if err := json.Unmarshal(data.Result, &items); err != nil {
			return nil, err
		}
		series := make([]Series, 0, len(items))
		for _, item := range items {
			sample, err := parseSample(item.Value)
			if err != nil {
				return nil, err
			}
			series = append(series, Series{Labels: item.Metric, Samples: []Sample{sample}})
		}
		return series, nil

	case "matrix":
		var items []struct {
			Metric map[string]string `json:"metric"`
			Values [][2]any          `json:"values"`
		}
		if err := json.Unmarshal(data.Result, &items); err != nil {
			return nil, err
		}
		series := make([]Series, 0, len(items))
		for _, item := range items {
			s := Series{Labels: item.Metric}
			for _, pair := range item.Values {
				sample, err := parseSample(pair)
				if err != nil {
					return nil, err
				}
				s.Samples = append(s.Samples, sample)
			}
			series = append(series, s)
		}
		return series, nil

	case "scalar":
		var pair [2]any
		if err := json.Unmarshal(data.Result, &pair); err != nil {
			return nil, err
		}
		sample, err := parseSample(pair)
		if err != nil {
			return nil, err
		}
		return []Series{{Labels: map[string]string{}, Samples: []Sample{sample}}}, nil

	default:
		return nil, fmt.Errorf("暂不支持的结果类型 %q", data.ResultType)
	}
}

// parseSample 解析 [时间戳(秒, 数字), "数值"(字符串)] 这样的数据点。
func parseSample(pair [2]any) (Sample, error) {
	seconds, ok := pair[0].(float64)
	if !ok {
		return Sample{}, fmt.Errorf("时间戳格式不对: %v", pair[0])
	}
	text, ok := pair[1].(string)
	if !ok {
		return Sample{}, fmt.Errorf("数值格式不对: %v", pair[1])
	}
	value, err := strconv.ParseFloat(text, 64) // 能识别 "NaN"、"+Inf"
	if err != nil {
		return Sample{}, fmt.Errorf("数值 %q 无法解析", text)
	}
	whole := int64(seconds)
	nanos := int64((seconds - float64(whole)) * 1e9)
	return Sample{Time: time.Unix(whole, nanos), Value: value}, nil
}

// formatTime 把时间转成 Prometheus 接受的 Unix 秒（可带小数）。
func formatTime(t time.Time) string {
	return strconv.FormatFloat(float64(t.UnixMilli())/1000, 'f', 3, 64)
}
