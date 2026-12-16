package tools

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"github.com/zed123-hub/simpleops-agent/internal/connector/prometheus"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/secretref"
	"github.com/zed123-hub/simpleops-agent/internal/sensitive"
)

// 结果规模上限：返回给模型的序列条数，以及允许查询的最长时间段。
const (
	maxSeriesForModel = 10
	maxQueryRange     = 31 * 24 * time.Hour
)

// queryPrometheusInput 是 query_prometheus 的参数（字段说明会原样告诉模型）。
type queryPrometheusInput struct {
	PromQL       string `json:"promql" jsonschema_description:"要执行的 PromQL 表达式"`
	Start        string `json:"start,omitempty" jsonschema_description:"区间查询的开始时间。支持 RFC3339（如 2026-12-07T15:00:00+09:00）或相对时间（如 now-1h）。留空表示只查一个时间点"`
	End          string `json:"end,omitempty" jsonschema_description:"区间查询的结束时间，或瞬时查询的时间点。写法同 start，留空表示现在"`
	Step         string `json:"step,omitempty" jsonschema_description:"区间查询的采样间隔，如 60s、5m。留空时自动选择"`
	DatasourceID string `json:"datasource_id,omitempty" jsonschema_description:"要查询的 Prometheus 的 ID。环境里只有一个 Prometheus 时可以不填"`
	Title        string `json:"title,omitempty" jsonschema_description:"用一句话说明这次查的是什么（和答复用同一种语言），例如：vm-01 的 CPU 使用率。会显示在来源列表里"`
	Environment  string `json:"environment,omitempty" jsonschema_description:"可选。查同一项目别的环境的 Prometheus 时填那个环境的 ID，不填就是当前环境"`
}

// seriesSummary 是一条时间序列的统计摘要。模型读摘要比读几百个原始点更准确。
type seriesSummary struct {
	Labels string  `json:"labels"`
	Latest float64 `json:"latest"`
	// 以下字段只有区间查询才有。
	Min    *float64 `json:"min,omitempty"`
	Max    *float64 `json:"max,omitempty"`
	MaxAt  string   `json:"max_at,omitempty"`
	Avg    *float64 `json:"avg,omitempty"`
	Points int      `json:"points"`
}

// newQueryPrometheusTool 创建“查询 Prometheus”工具。
func newQueryPrometheusTool(rc *runContext) (tool.BaseTool, error) {
	return utils.InferTool(NameQueryPrometheus,
		"在当前环境登记的 Prometheus 上执行只读 PromQL 查询。只填 end（或都不填）是瞬时查询；"+
			"填了 start 是区间查询，返回每条序列的最新值、最小值、最大值（及出现时间）和平均值。",
		func(ctx context.Context, in queryPrometheusInput) (Output, error) {
			there, denied := rc.enter(ctx, in.Environment, NameQueryPrometheus, evidence.Evidence{
				Kind: evidence.KindPrometheus, Title: firstNonEmpty(in.Title, "Prometheus 查询"), Query: in.PromQL})
			if denied != nil {
				return *denied, nil
			}
			return there.done(ctx, NameQueryPrometheus, there.queryPrometheus(ctx, in), in.PromQL), nil
		})
}

// queryPrometheus 执行查询并留下证据。无论成功失败都返回 Output，不中断对话。
func (rc *runContext) queryPrometheus(ctx context.Context, in queryPrometheusInput) Output {
	now := time.Now()
	item := evidence.Evidence{
		Kind:  evidence.KindPrometheus,
		Title: firstNonEmpty(in.Title, "Prometheus 查询"),
		Query: in.PromQL,
	}
	fail := func(status evidence.Status, err error) Output {
		item.Status, item.Error, item.Summary = status, err.Error(), "查询未完成："+err.Error()
		return rc.record(item, nil)
	}

	// 第一步：找到要查的 Prometheus（只能是本环境登记过的）。
	source, err := rc.deps.Inventory.Prometheus(rc.scope, in.DatasourceID)
	if err != nil {
		item.Target = rc.scope.String()
		return fail(evidence.StatusError, err)
	}
	item.Target = rc.scope.ResourceRef(source.ID)

	if strings.TrimSpace(in.PromQL) == "" {
		return fail(evidence.StatusError, fmt.Errorf("promql 不能为空"))
	}

	// 第二步：解析时间。
	end, err := parseTime(in.End, now, rc.location)
	if err != nil {
		return fail(evidence.StatusError, err)
	}
	isRange := strings.TrimSpace(in.Start) != ""
	var start time.Time
	var step time.Duration
	if isRange {
		if start, err = parseTime(in.Start, now, rc.location); err != nil {
			return fail(evidence.StatusError, err)
		}
		if !start.Before(end) {
			return fail(evidence.StatusError, fmt.Errorf("开始时间必须早于结束时间"))
		}
		if end.Sub(start) > maxQueryRange {
			return fail(evidence.StatusError, fmt.Errorf("时间段最长 31 天"))
		}
		step = autoStep(start, end)
		if in.Step != "" {
			if step, err = parseDuration(in.Step); err != nil || step <= 0 {
				return fail(evidence.StatusError, fmt.Errorf("step %q 无效", in.Step))
			}
		}
		item.RangeStart, item.RangeEnd = &start, &end
	} else {
		item.RangeEnd = &end
	}

	// 第三步：生成 Grafana 链接（有配置才生成）。即使查询失败也附上，方便人工核对。
	item.Link, item.LinkLabel = rc.grafanaLink(source, in.PromQL, start, end, isRange)

	// 第四步：真正查询。
	client, err := rc.prometheusClient(source)
	if err != nil {
		return fail(evidence.StatusError, err)
	}
	var series []prometheus.Series
	if isRange {
		series, err = client.QueryRange(ctx, in.PromQL, start, end, step)
	} else {
		series, err = client.QueryInstant(ctx, in.PromQL, end)
	}
	if err != nil {
		return fail(evidence.StatusError, err)
	}

	// 第五步：整理结果。
	if len(series) == 0 {
		item.Status = evidence.StatusEmpty
		item.Summary = "查询成功，但没有数据（指标不存在、标签不匹配，或该时间段没有采集）"
		return rc.record(item, map[string]any{"series": []seriesSummary{}})
	}

	summaries := summarizeSeries(series, rc.location)
	for i := range summaries { // 标签值里偶尔有带密码的地址（例如 instance="user:pass@host"），先打码
		summaries[i].Labels, _ = sensitive.MaskSecrets(summaries[i].Labels)
	}
	item.Status = evidence.StatusOK
	item.Summary = describeSummaries(summaries, isRange)
	// 详情里列出交给模型的全部数字，答复里的每个数都能在来源里核对到。
	item.Detail = truncate(describeDetail(summaries, isRange, step), 4000)

	data := map[string]any{
		"query_type":   map[bool]string{true: "range", false: "instant"}[isRange],
		"series_total": len(series),
		"series":       capSummaries(summaries),
	}
	if isRange {
		data["step"] = step.String()
	}
	return rc.record(item, data)
}

// prometheusClient 根据登记信息创建客户端，凭据在这里才从引用中读取。
func (rc *runContext) prometheusClient(source *inventory.Middleware) (*prometheus.Client, error) {
	var auth prometheus.Auth
	switch source.Auth.Method {
	case "basic":
		password, err := secretref.Resolve(source.Auth.CredentialRef)
		if err != nil {
			return nil, err
		}
		auth = prometheus.Auth{Username: source.Auth.Username, Password: password}
	case "bearer":
		token, err := secretref.Resolve(source.Auth.CredentialRef)
		if err != nil {
			return nil, err
		}
		auth = prometheus.Auth{BearerToken: token}
	}
	return prometheus.NewClient(source.URL, auth, rc.deps.PrometheusTimeout), nil
}

// grafanaLink 生成“在 Grafana 中打开”的链接（Explore 页面，已选好时间段）。
// 只有项目登记了自己的 Grafana 和对应数据源（grafana_link）时才生成，否则不附链接。
// 瞬时查询显示该时间点之前 1 小时的图表。
func (rc *runContext) grafanaLink(source *inventory.Middleware, promQL string, start, end time.Time, isRange bool) (string, string) {
	grafana, datasourceUID := rc.deps.Inventory.GrafanaFor(rc.scope, source)
	if grafana == nil {
		return "", ""
	}
	if !isRange {
		start = end.Add(-time.Hour)
	}
	link, err := evidence.GrafanaExploreLink(grafana.LinkBaseURL(), grafana.GrafanaOrgID(), datasourceUID, promQL, start, end)
	if err != nil {
		return "", ""
	}
	return link, "在 Grafana 中打开（已选好时间段）"
}

// summarizeSeries 把每条序列压缩成统计摘要，按最新值从大到小排序。
func summarizeSeries(series []prometheus.Series, location *time.Location) []seriesSummary {
	result := make([]seriesSummary, 0, len(series))
	for _, s := range series {
		if len(s.Samples) == 0 {
			continue
		}
		summary := seriesSummary{
			Labels: formatLabels(s.Labels),
			Latest: round(s.Samples[len(s.Samples)-1].Value),
			Points: len(s.Samples),
		}
		if len(s.Samples) > 1 {
			minV, maxV, sum := math.Inf(1), math.Inf(-1), 0.0
			var maxAt time.Time
			valid := 0
			for _, p := range s.Samples {
				if math.IsNaN(p.Value) || math.IsInf(p.Value, 0) {
					continue
				}
				valid++
				sum += p.Value
				minV = math.Min(minV, p.Value)
				if p.Value > maxV {
					maxV, maxAt = p.Value, p.Time
				}
			}
			if valid > 0 {
				minR, maxR, avgR := round(minV), round(maxV), round(sum/float64(valid))
				summary.Min, summary.Max, summary.Avg = &minR, &maxR, &avgR
				summary.MaxAt = maxAt.In(location).Format("2006-01-02 15:04:05")
			}
		}
		result = append(result, summary)
	}
	sort.SliceStable(result, func(i, j int) bool { return result[i].Latest > result[j].Latest })
	return result
}

// capSummaries 只把前若干条序列交给模型，避免结果过长。
func capSummaries(list []seriesSummary) []seriesSummary {
	if len(list) > maxSeriesForModel {
		return list[:maxSeriesForModel]
	}
	return list
}

// describeSummaries 生成给人看的一句话摘要（最多列 3 条序列）。
func describeSummaries(list []seriesSummary, isRange bool) string {
	var parts []string
	for i, s := range list {
		if i == 3 {
			parts = append(parts, fmt.Sprintf("……共 %d 条序列", len(list)))
			break
		}
		if isRange && s.Max != nil {
			parts = append(parts, fmt.Sprintf("%s 最新 %s，最小 %s，最大 %s（%s），平均 %s",
				s.Labels, num(s.Latest), num(*s.Min), num(*s.Max), s.MaxAt, num(*s.Avg)))
		} else {
			parts = append(parts, fmt.Sprintf("%s = %s", s.Labels, num(s.Latest)))
		}
	}
	return strings.Join(parts, "；")
}

// describeDetail 生成来源详情：交给模型的每条序列一行，写全所有统计值和采样点数。
// 摘要只列 3 条，详情和模型看到的完全一致（最多 maxSeriesForModel 条）。
func describeDetail(list []seriesSummary, isRange bool, step time.Duration) string {
	var b strings.Builder
	if isRange {
		fmt.Fprintf(&b, "区间查询，采样间隔 %s，共 %d 条序列\n", step, len(list))
	} else {
		fmt.Fprintf(&b, "瞬时查询，共 %d 条序列\n", len(list))
	}
	for _, s := range capSummaries(list) {
		if isRange && s.Max != nil {
			fmt.Fprintf(&b, "%s：最新 %s，最小 %s，最大 %s（%s），平均 %s，%d 个采样点\n",
				s.Labels, num(s.Latest), num(*s.Min), num(*s.Max), s.MaxAt, num(*s.Avg), s.Points)
		} else {
			fmt.Fprintf(&b, "%s = %s\n", s.Labels, num(s.Latest))
		}
	}
	if len(list) > maxSeriesForModel {
		fmt.Fprintf(&b, "（只列出前 %d 条，其余未交给模型）\n", maxSeriesForModel)
	}
	return strings.TrimRight(b.String(), "\n")
}

// formatLabels 把标签格式化成 {a="1", b="2"}，按键名排序保证每次输出一致。
func formatLabels(labels map[string]string) string {
	if len(labels) == 0 {
		return "{}"
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%q", k, labels[k]))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// round 保留 4 位有效数字，避免模型看到 12.345678901 这样的长尾。
func round(v float64) float64 {
	if v == 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	rounded, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'g', 4, 64), 64)
	return rounded
}

// num 把数字格式化成易读的文字。
func num(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// firstNonEmpty 返回第一个非空字符串。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
