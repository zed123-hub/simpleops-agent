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
	PromQL       string `json:"promql"`
	Start        string `json:"start,omitempty"`
	End          string `json:"end,omitempty"`
	Step         string `json:"step,omitempty"`
	DatasourceID string `json:"datasource_id,omitempty"`
	Title        string `json:"title,omitempty"`
	Environment  string `json:"environment,omitempty"`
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
	return inferTool(NameQueryPrometheus, nil,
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

	// 第三步：生成查看链接（有配置才生成）。即使查询失败也附上，方便人工核对。
	item.Link, item.LinkLabel = rc.sourceLink(source, in.PromQL, start, end, isRange)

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

	common, summaries := summarizeSeries(series, rc.location)
	// 标签值里偶尔有带密码的地址（例如 instance="user:pass@host"），先打码
	common, _ = sensitive.MaskSecrets(common)
	for i := range summaries {
		summaries[i].Labels, _ = sensitive.MaskSecrets(summaries[i].Labels)
	}
	item.Status = evidence.StatusOK
	item.Summary = describeSummaries(summaries, isRange)
	// 详情里列出交给模型的全部数字，答复里的每个数都能在来源里核对到。
	item.Detail = truncate(describeDetail(common, summaries, isRange, step), 4000)

	data := map[string]any{
		"query_type":   map[bool]string{true: "range", false: "instant"}[isRange],
		"series_total": len(series),
		"series":       capSummaries(summaries),
	}
	if common != "" {
		data["common_labels"] = common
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

// sourceLink 生成证据旁边“在 … 中打开”的链接（已选好时间段）：
// 登记了 link_template 就按模板指向项目方准备的只读查看页面，否则有 grafana_link 时用 Grafana Explore，都没有就不附链接。
// 瞬时查询显示该时间点之前 1 小时。
func (rc *runContext) sourceLink(source *inventory.Middleware, promQL string, start, end time.Time, isRange bool) (string, string) {
	if !isRange {
		start = end.Add(-time.Hour)
	}
	return rc.deps.Inventory.SourceLink(rc.scope, source, "prometheus", promQL, start, end)
}

// summarizeSeries 把每条序列压缩成统计摘要，按最新值从大到小排序。
// 有两条以上序列时，所有序列都一样的标签（job、namespace、pod 之类）只在 common 里写一次，
// 每条序列的 Labels 只写不一样的部分：12-19 的一次调查里 39 条序列每条都重复 8 个相同的标签，
// 这些字每调用一次模型就重发一次，白白占掉 token，人也看不出各条序列差在哪。
func summarizeSeries(series []prometheus.Series, location *time.Location) (common string, result []seriesSummary) {
	shared := commonLabels(series)
	if len(shared) > 0 {
		common = formatLabels(shared)
	}
	result = make([]seriesSummary, 0, len(series))
	for _, s := range series {
		if len(s.Samples) == 0 {
			continue
		}
		summary := seriesSummary{
			Labels: formatLabels(withoutLabels(s.Labels, shared)),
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
	return common, result
}

// commonLabels 返回所有序列取值都一样的标签。只有一条序列时不提取（整条序列的标签照原样写）。
func commonLabels(series []prometheus.Series) map[string]string {
	var withSamples []prometheus.Series
	for _, s := range series {
		if len(s.Samples) > 0 {
			withSamples = append(withSamples, s)
		}
	}
	if len(withSamples) < 2 {
		return nil
	}
	shared := map[string]string{}
	for k, v := range withSamples[0].Labels {
		shared[k] = v
	}
	for _, s := range withSamples[1:] {
		for k, v := range shared {
			if got, ok := s.Labels[k]; !ok || got != v {
				delete(shared, k)
			}
		}
	}
	return shared
}

// withoutLabels 返回 labels 去掉 drop 里那些键以后的副本。
func withoutLabels(labels, drop map[string]string) map[string]string {
	if len(drop) == 0 {
		return labels
	}
	rest := make(map[string]string, len(labels))
	for k, v := range labels {
		if _, ok := drop[k]; !ok {
			rest[k] = v
		}
	}
	return rest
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
// 摘要只列 3 条，详情和模型看到的完全一致（最多 maxSeriesForModel 条）。common 是各条序列共同的标签，没有时为空。
func describeDetail(common string, list []seriesSummary, isRange bool, step time.Duration) string {
	var b strings.Builder
	if isRange {
		fmt.Fprintf(&b, "区间查询，采样间隔 %s，共 %d 条序列\n", step, len(list))
	} else {
		fmt.Fprintf(&b, "瞬时查询，共 %d 条序列\n", len(list))
	}
	if common != "" {
		fmt.Fprintf(&b, "各条序列共同的标签：%s（下面每行只写不一样的标签）\n", common)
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
