// Package loki 是 Grafana Loki 的只读客户端。
//
// 和 prometheus 包一样，它只负责调用 Loki 的 HTTP 查询接口、把结果解析成 Go 结构；
// 不知道大模型、不知道证据，归并、打码、截断这些由上层工具（agent/tools/query_loki.go）负责。
//
// 只用到下面三个官方接口，都是 GET、都是只读的（写入接口 /loki/api/v1/push、删除接口一律不碰）：
//
//	GET /loki/api/v1/query_range         —— 一段时间内的日志行（日志查询）或数值序列（指标查询）
//	GET /loki/api/v1/labels              —— 有哪些标签名
//	GET /loki/api/v1/label/<名字>/values —— 某个标签有哪些值
//
// 多租户 Loki 要带 X-Scope-OrgID 请求头（登记里的 tenant_id）。
// https://grafana.com/docs/loki/latest/reference/loki-http-api/
package loki

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Auth 是访问 Loki 的认证信息。字段为空表示不需要认证。
type Auth struct {
	Username    string // basic 认证用户名（Grafana Cloud / GEL 常用：用户名是实例 ID 或租户名）
	Password    string // basic 认证密码
	BearerToken string // bearer 令牌
}

// Client 是一个 Loki 实例的客户端。
type Client struct {
	baseURL    string
	auth       Auth
	tenantID   string
	httpClient *http.Client
}

// NewClient 创建客户端。baseURL 例如 "http://10.0.1.5:3100"（不带 /loki/api/v1）。
func NewClient(baseURL string, auth Auth, tenantID string, timeout time.Duration) *Client {
	return &Client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		auth:       auth,
		tenantID:   strings.TrimSpace(tenantID),
		httpClient: &http.Client{Timeout: timeout},
	}
}

// Entry 是一行日志：时间 + 内容。
type Entry struct {
	Time time.Time
	Line string
}

// Stream 是一个日志流：一组标签 + 若干行日志。
type Stream struct {
	Labels  map[string]string
	Entries []Entry
}

// Sample 是指标查询的一个数据点。
type Sample struct {
	Time  time.Time
	Value float64
}

// Series 是指标查询（count_over_time、rate 等）返回的一条序列。
type Series struct {
	Labels  map[string]string
	Samples []Sample
}

// Result 是一次查询的结果：日志查询填 Streams，指标查询填 Series。
type Result struct {
	// Type 是 Loki 返回的 resultType：streams（日志行）、matrix（区间指标）、vector（瞬时指标）。
	Type    string
	Streams []Stream
	Series  []Series
}

// IsLogs 表示结果是日志行（而不是数值）。
func (r Result) IsLogs() bool { return r.Type == "streams" }

// QueryRange 执行一次区间查询。
//   - limit 是最多返回多少行日志（只对日志查询有效），direction 固定 backward：取最新的若干行；
//   - step 只对指标查询有效，0 表示让 Loki 自己选。
func (c *Client) QueryRange(ctx context.Context, logQL string, start, end time.Time, limit int, step time.Duration) (Result, error) {
	params := url.Values{}
	params.Set("query", logQL)
	params.Set("start", strconv.FormatInt(start.UnixNano(), 10))
	params.Set("end", strconv.FormatInt(end.UnixNano(), 10))
	params.Set("direction", "backward")
	if limit > 0 {
		params.Set("limit", strconv.Itoa(limit))
	}
	if step > 0 {
		params.Set("step", strconv.FormatFloat(step.Seconds(), 'f', -1, 64))
	}
	var data struct {
		ResultType string          `json:"resultType"`
		Result     json.RawMessage `json:"result"`
	}
	if err := c.get(ctx, "/loki/api/v1/query_range", params, &data); err != nil {
		return Result{}, err
	}
	return parseResult(data.ResultType, data.Result)
}

// Labels 返回一段时间内出现过的标签名（按字母排序）。
func (c *Client) Labels(ctx context.Context, start, end time.Time) ([]string, error) {
	var names []string
	if err := c.get(ctx, "/loki/api/v1/labels", timeParams(start, end), &names); err != nil {
		return nil, err
	}
	sort.Strings(names)
	return names, nil
}

// LabelValues 返回某个标签在一段时间内出现过的值（按字母排序）。
func (c *Client) LabelValues(ctx context.Context, name string, start, end time.Time) ([]string, error) {
	var values []string
	if err := c.get(ctx, "/loki/api/v1/label/"+url.PathEscape(name)+"/values", timeParams(start, end), &values); err != nil {
		return nil, err
	}
	sort.Strings(values)
	return values, nil
}

// Ping 检查 Loki 是否可用：列一下最近一小时的标签名（这是查询账号一定有权限的只读接口）。
func (c *Client) Ping(ctx context.Context) error {
	now := time.Now()
	_, err := c.Labels(ctx, now.Add(-time.Hour), now)
	return err
}

func timeParams(start, end time.Time) url.Values {
	params := url.Values{}
	params.Set("start", strconv.FormatInt(start.UnixNano(), 10))
	params.Set("end", strconv.FormatInt(end.UnixNano(), 10))
	return params
}

// apiResponse 是 Loki 接口返回的 JSON 外壳（和 Prometheus 的写法一样）。
type apiResponse struct {
	Status    string          `json:"status"`
	ErrorType string          `json:"errorType"`
	Error     string          `json:"error"`
	Data      json.RawMessage `json:"data"`
}

// maxBody 是最多读多少字节的响应。日志行可能很长，比 Prometheus 多给一些，但仍然要有上限。
const maxBody = 16 << 20

// get 发出 GET 请求并把 data 字段解析到 out。
func (c *Client) get(ctx context.Context, path string, params url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path+"?"+params.Encode(), nil)
	if err != nil {
		return err
	}
	switch {
	case c.auth.BearerToken != "":
		req.Header.Set("Authorization", "Bearer "+c.auth.BearerToken)
	case c.auth.Username != "":
		req.SetBasicAuth(c.auth.Username, c.auth.Password)
	}
	if c.tenantID != "" {
		req.Header.Set("X-Scope-OrgID", c.tenantID)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("连接 Loki 失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return fmt.Errorf("读取 Loki 响应失败: %w", err)
	}
	if len(body) > maxBody {
		return fmt.Errorf("Loki 返回的内容超过 %d MB，请缩短时间段或加上更精确的筛选条件", maxBody>>20)
	}

	var parsed apiResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		// 出错时 Loki 常常直接返回一行纯文本（例如 LogQL 语法错误、没带租户头），原样带上方便排查
		text := strings.TrimSpace(string(body))
		if len(text) > 300 {
			text = text[:300] + "…"
		}
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Errorf("Loki 拒绝访问（HTTP %d），检查只读账号或租户：%s", resp.StatusCode, text)
		}
		if text == "" {
			return fmt.Errorf("Loki 返回了无法解析的内容（HTTP %d）", resp.StatusCode)
		}
		return fmt.Errorf("Loki 查询失败（HTTP %d）：%s", resp.StatusCode, text)
	}
	if parsed.Status != "success" {
		return fmt.Errorf("Loki 查询失败（%s）: %s", parsed.ErrorType, parsed.Error)
	}
	if err := json.Unmarshal(parsed.Data, out); err != nil {
		return fmt.Errorf("Loki 返回的数据格式不对: %w", err)
	}
	return nil
}

// parseResult 按 resultType 解析结果。
func parseResult(resultType string, raw json.RawMessage) (Result, error) {
	result := Result{Type: resultType}
	switch resultType {
	case "streams":
		var items []struct {
			Stream map[string]string `json:"stream"`
			Values [][2]string       `json:"values"` // [纳秒时间戳字符串, 日志行]
		}
		if err := json.Unmarshal(raw, &items); err != nil {
			return result, err
		}
		for _, item := range items {
			s := Stream{Labels: item.Stream}
			for _, pair := range item.Values {
				ns, err := strconv.ParseInt(pair[0], 10, 64)
				if err != nil {
					return result, fmt.Errorf("日志时间戳格式不对: %q", pair[0])
				}
				s.Entries = append(s.Entries, Entry{Time: time.Unix(0, ns), Line: pair[1]})
			}
			result.Streams = append(result.Streams, s)
		}
	case "matrix":
		var items []struct {
			Metric map[string]string `json:"metric"`
			Values [][2]any          `json:"values"`
		}
		if err := json.Unmarshal(raw, &items); err != nil {
			return result, err
		}
		for _, item := range items {
			s := Series{Labels: item.Metric}
			for _, pair := range item.Values {
				sample, err := parseSample(pair)
				if err != nil {
					return result, err
				}
				s.Samples = append(s.Samples, sample)
			}
			result.Series = append(result.Series, s)
		}
	case "vector":
		var items []struct {
			Metric map[string]string `json:"metric"`
			Value  [2]any            `json:"value"`
		}
		if err := json.Unmarshal(raw, &items); err != nil {
			return result, err
		}
		for _, item := range items {
			sample, err := parseSample(item.Value)
			if err != nil {
				return result, err
			}
			result.Series = append(result.Series, Series{Labels: item.Metric, Samples: []Sample{sample}})
		}
	default:
		return result, fmt.Errorf("暂不支持的结果类型 %q", resultType)
	}
	return result, nil
}

// parseSample 解析 [秒(数字), "数值"(字符串)] 这样的数据点。
func parseSample(pair [2]any) (Sample, error) {
	seconds, ok := pair[0].(float64)
	if !ok {
		return Sample{}, fmt.Errorf("时间戳格式不对: %v", pair[0])
	}
	text, ok := pair[1].(string)
	if !ok {
		return Sample{}, fmt.Errorf("数值格式不对: %v", pair[1])
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return Sample{}, fmt.Errorf("数值 %q 无法解析", text)
	}
	whole := int64(seconds)
	return Sample{Time: time.Unix(whole, int64((seconds-float64(whole))*1e9)), Value: value}, nil
}
