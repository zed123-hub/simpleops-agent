package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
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
//
// 只给最高、最低、平均（rc.9 以前）答不出“曲线是什么形状”“什么时候开始涨的”，
// 所以区间查询还给：起始值、最低值出现的时间、相邻两点之间变化最大的一步，以及按时间均匀取的走势 trend。
type seriesSummary struct {
	Labels string `json:"labels"`
	Latest number `json:"latest"`
	// 以下字段只有区间查询才有。
	First   *float64 `json:"first,omitempty"`    // 第一个采样点的值
	FirstAt string   `json:"first_at,omitempty"` // 第一个采样点的时间（数据不是从时间段开头就有时，和 start 不一样）
	// NoData 是时间段里没有数据的部分，例如“09:35–14:22 没有数据（4 小时 47 分）”：机器没开、采集中断时
	// 不能把有数据的那一小段说成“整段时间”（真遇到过：前 5 小时没数据，答复却写“过去 6 小时整体平稳”）。
	NoData string   `json:"no_data,omitempty"`
	Min    *float64 `json:"min,omitempty"`
	MinAt  string   `json:"min_at,omitempty"`
	Max    *float64 `json:"max,omitempty"`
	MaxAt  string   `json:"max_at,omitempty"`
	Avg    *float64 `json:"avg,omitempty"`
	// Jump 是相邻两个采样点之间变化最大的一步，例如“15:32 → 15:33 +45.2（3.1 → 48.3）”，看突变发生在什么时候。
	Jump string `json:"jump,omitempty"`
	// Trend 是走势：把时间段均匀分成若干段，每段一个“时间 平均值”，例如“15:00 12.3”，看曲线形状。
	// 采样点不多时就是原始点。
	Trend  []string `json:"trend,omitempty"`
	Points int      `json:"points"`
}

// number 是可能为 NaN、±Inf 的数。JSON 里没有这几个值，直接写会报错（比例的分母是 0，整轮回答因此失败），
// 所以写成字符串 "NaN"、"+Inf"、"-Inf"；普通的数照常写成数字。
type number float64

func (n number) MarshalJSON() ([]byte, error) {
	if v := float64(n); !isFinite(v) {
		return json.Marshal(num(v))
	}
	return json.Marshal(float64(n))
}

// isFinite 判断是不是一个普通的数（不是 NaN，也不是无穷大）。
func isFinite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// 走势取几个点：序列少时多取一些，序列多时少取，免得结果太长。
const (
	trendPointsFew  = 12 // 不超过 3 条序列
	trendPointsMany = 6  // 更多序列时
)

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
		// 按约 1000 个点取（和 Grafana 看板的精度差不多），模型写了更粗的 step 也不用：交给模型的只是统计和走势，
		// 不随点数变长；点取粗了最高、最低会漏掉两点之间的尖峰（真遇到过：5 分钟一个点，最高 66.44，看板上是 68.4）。
		step = fineStep(start, end)
		if in.Step != "" {
			asked, err := parseDuration(in.Step)
			if err != nil || asked <= 0 {
				return fail(evidence.StatusError, fmt.Errorf("step %q 无效", in.Step))
			}
			step = min(step, asked)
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

	common, summaries := summarizeSeries(series, rc.location, window{start: start, end: end, step: step})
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
	var notes []string
	if isRange {
		data["step"] = step.String()
		notes = append(notes, fmt.Sprintf("min、max 是按 %s 一个点取出来的；要按原始采样的精确值，用 max_over_time / min_over_time 再查一次", step))
	}
	if note := counterNote(in.PromQL, summaries); note != "" {
		notes = append(notes, note)
	}
	if note := nanNote(series); note != "" {
		notes = append(notes, note)
	}
	if len(notes) > 0 {
		data["note"] = strings.Join(notes, "。")
	}
	return rc.record(item, data)
}

// counterFuncRe 匹配只看时间窗里相邻采样之间增量的函数。
var counterFuncRe = regexp.MustCompile(`\b(rate|irate|increase|delta|idelta)\s*\(`)

// counterNote 在用了 rate、increase 这类函数、又有结果是 0 时，提醒模型这些函数看不到哪些变化。
//
// 真遇到过：日志里 14:21:58 有一次 500、一次 503，increase(http_requests_total{code=~"5.."}[1h]) 却是 0，
// 答复说成“计数器没计入”。实际是那个状态码的序列这次才第一次出现，一出现就是 1，窗口里没有“0 → 1”这一步，
// increase 算不到。程序判断不了是哪种情况，只把这些函数的局限告诉模型，让它去查原始计数器再下结论。
func counterNote(promql string, summaries []seriesSummary) string {
	if !counterFuncRe.MatchString(promql) {
		return ""
	}
	zero := false
	for _, s := range summaries {
		if s.Latest == 0 || (s.Min != nil && *s.Min == 0) {
			zero = true
			break
		}
	}
	if !zero {
		return ""
	}
	return "rate、increase 只算时间窗里相邻两个采样之间的增量：序列在窗口里才第一次出现（计数器一出现就是 1）、" +
		"计数器重置、采集中断前后的那一下都算不进去，偶发的少量事件可能算出 0。结果是 0 不能证明没发生；" +
		"和日志对不上时，用区间查询看原始计数器（不套 rate/increase）从几点开始有数据、值有没有变，再下结论，" +
		"不要说成“没计入”“没埋点”"
}

// nanNote 在结果里有 NaN 或无穷大时，告诉模型它们是什么意思、统计里没有算它们。
func nanNote(series []prometheus.Series) string {
	for _, s := range series {
		if len(validSamples(s.Samples)) < len(s.Samples) {
			return "NaN、+Inf、-Inf 是算不出来的值，多半是除法的分母为 0（例如这段时间没有请求）。它不等于 0，也说明不了正常还是异常：" +
				"要下结论就把分子、分母分开查。min、max、avg、trend 没有算这些点，no_data 里可能包含它们"
		}
	}
	return ""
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

// summarizeSeries 把每条序列压缩成统计摘要，按最新值从大到小排序（NaN 排最后）。
// 有两条以上序列时，所有序列都一样的标签（job、namespace、pod 之类）只在 common 里写一次，
// 每条序列的 Labels 只写不一样的部分：有一次调查里 39 条序列每条都重复 8 个相同的标签，
// 这些字每调用一次模型就重发一次，白白占掉 token，人也看不出各条序列差在哪。
//
// w 是查询的时间段（瞬时查询为零值），用来找出时间段里没有数据的部分。
func summarizeSeries(series []prometheus.Series, location *time.Location, w window) (common string, result []seriesSummary) {
	shared := commonLabels(series)
	if len(shared) > 0 {
		common = formatLabels(shared)
	}
	result = make([]seriesSummary, 0, len(series))
	withSamples := 0
	for _, s := range series {
		if len(s.Samples) > 0 {
			withSamples++
		}
	}
	trendPoints := trendPointsFew
	if withSamples > 3 {
		trendPoints = trendPointsMany
	}
	for _, s := range series {
		if len(s.Samples) == 0 {
			continue
		}
		summary := seriesSummary{
			Labels: formatLabels(withoutLabels(s.Labels, shared)),
			Latest: number(round(s.Samples[len(s.Samples)-1].Value)),
			Points: len(s.Samples),
		}
		if len(s.Samples) > 1 {
			summarizeRange(&summary, validSamples(s.Samples), location, trendPoints, w)
		}
		result = append(result, summary)
	}
	sort.SliceStable(result, func(i, j int) bool {
		a, b := float64(result[i].Latest), float64(result[j].Latest)
		return a > b || !math.IsNaN(a) && math.IsNaN(b) // NaN 和谁比都是 false，不单独处理会把别的序列的顺序也打乱
	})
	return common, result
}

// validSamples 去掉 NaN 和无穷大（Prometheus 除以 0 之类会出现），它们不参与统计。
func validSamples(samples []prometheus.Sample) []prometheus.Sample {
	out := make([]prometheus.Sample, 0, len(samples))
	for _, p := range samples {
		if isFinite(p.Value) {
			out = append(out, p)
		}
	}
	return out
}

// window 是区间查询的时间段和采样间隔。
type window struct {
	start, end time.Time
	step       time.Duration
}

// fineStep 是区间查询的采样间隔：按约 1000 个点取，最细 15 秒（常见的采集间隔）。
func fineStep(start, end time.Time) time.Duration {
	step := end.Sub(start) / 1000
	if step < 15*time.Second {
		step = 15 * time.Second
	}
	return step.Round(time.Second)
}

// summarizeRange 填区间查询才有的字段：起始值（及时间）、没有数据的部分、最低和最高（及出现时间）、平均、
// 变化最大的一步、走势。
func summarizeRange(summary *seriesSummary, samples []prometheus.Sample, location *time.Location, trendPoints int, w window) {
	if len(samples) == 0 {
		return
	}
	layout := timeLayout(samples[0].Time, samples[len(samples)-1].Time, location)
	minP, maxP, sum := samples[0], samples[0], 0.0
	for _, p := range samples {
		sum += p.Value
		if p.Value < minP.Value {
			minP = p
		}
		if p.Value > maxP.Value {
			maxP = p
		}
	}
	first, minR, maxR, avgR := round(samples[0].Value), round(minP.Value), round(maxP.Value), round(sum/float64(len(samples)))
	summary.First, summary.Min, summary.Max, summary.Avg = &first, &minR, &maxR, &avgR
	summary.FirstAt = samples[0].Time.In(location).Format("2006-01-02 15:04:05")
	summary.NoData = noData(samples, w, location, layout)
	summary.MinAt = minP.Time.In(location).Format("2006-01-02 15:04:05")
	summary.MaxAt = maxP.Time.In(location).Format("2006-01-02 15:04:05")
	summary.Jump = biggestJump(samples, location, layout)
	summary.Trend = trend(samples, trendPoints, location, layout)
}

// noData 找出时间段里没有数据的部分：开头、结尾，以及中间相邻两点隔得太久的地方（超过 3 个采样间隔、且超过 2 分钟）。
// 最多写 3 段，再多写“等 N 段”。w 为零值（不知道时间段，或者日志条数这种没有点也正常的序列）时不找。
func noData(samples []prometheus.Sample, w window, location *time.Location, layout string) string {
	if len(samples) == 0 || w.start.IsZero() {
		return ""
	}
	minGap := max(3*w.step, 2*time.Minute)
	layout = timeLayout(w.start, w.end, location)
	var gaps []string
	add := func(from, to time.Time) {
		gaps = append(gaps, fmt.Sprintf("%s–%s 没有数据（%s）", from.In(location).Format(layout), to.In(location).Format(layout),
			humanDuration(to.Sub(from))))
	}
	if samples[0].Time.Sub(w.start) > minGap {
		add(w.start, samples[0].Time)
	}
	for i := 1; i < len(samples); i++ {
		if samples[i].Time.Sub(samples[i-1].Time) > minGap {
			add(samples[i-1].Time, samples[i].Time)
		}
	}
	if w.end.Sub(samples[len(samples)-1].Time) > minGap {
		add(samples[len(samples)-1].Time, w.end)
	}
	if len(gaps) > 3 {
		return strings.Join(gaps[:3], "；") + fmt.Sprintf("；等 %d 段", len(gaps))
	}
	return strings.Join(gaps, "；")
}

// humanDuration 把时长写成“4 小时 47 分”“12 分钟”“2 天 3 小时”。
func humanDuration(d time.Duration) string {
	d = d.Round(time.Minute)
	days, hours, minutes := int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour), int(d%time.Hour/time.Minute)
	switch {
	case days > 0 && hours > 0:
		return fmt.Sprintf("%d 天 %d 小时", days, hours)
	case days > 0:
		return fmt.Sprintf("%d 天", days)
	case hours > 0 && minutes > 0:
		return fmt.Sprintf("%d 小时 %d 分", hours, minutes)
	case hours > 0:
		return fmt.Sprintf("%d 小时", hours)
	}
	return fmt.Sprintf("%d 分钟", max(minutes, 1))
}

// timeLayout 选走势里时间的写法：整段在同一天写“15:04”，跨天写“12-19 15:04”。
func timeLayout(start, end time.Time, location *time.Location) string {
	if start.In(location).Format("2006-01-02") == end.In(location).Format("2006-01-02") {
		return "15:04"
	}
	return "01-02 15:04"
}

// biggestJump 找相邻两个采样点之间变化最大的一步。值一直不变时返回空。
func biggestJump(samples []prometheus.Sample, location *time.Location, layout string) string {
	best := -1
	bestDelta := 0.0
	for i := 1; i < len(samples); i++ {
		if d := math.Abs(samples[i].Value - samples[i-1].Value); d > bestDelta {
			best, bestDelta = i, d
		}
	}
	if best < 0 {
		return ""
	}
	from, to := samples[best-1], samples[best]
	sign := "+"
	if to.Value < from.Value {
		sign = "-"
	}
	return fmt.Sprintf("%s → %s %s%s（%s → %s）", from.Time.In(location).Format(layout), to.Time.In(location).Format(layout),
		sign, num(round(bestDelta)), num(round(from.Value)), num(round(to.Value)))
}

// trend 把采样点按时间均匀分成最多 n 段，每段写“段开头的时间 这段的平均值”。点数不超过 n 时每个点一项。
// 用平均值是为了看形状；尖峰会被平均掉，所以另外给了最高、最低和它们出现的时间。
func trend(samples []prometheus.Sample, n int, location *time.Location, layout string) []string {
	if n <= 0 || len(samples) == 0 {
		return nil
	}
	if len(samples) <= n {
		out := make([]string, len(samples))
		for i, p := range samples {
			out[i] = p.Time.In(location).Format(layout) + " " + num(round(p.Value))
		}
		return out
	}
	start, end := samples[0].Time, samples[len(samples)-1].Time
	width := end.Sub(start) / time.Duration(n)
	if width <= 0 {
		return nil
	}
	out := make([]string, 0, n)
	i := 0
	for b := 0; b < n; b++ {
		bucketStart := start.Add(time.Duration(b) * width)
		bucketEnd := bucketStart.Add(width)
		sum, count := 0.0, 0
		for ; i < len(samples) && (samples[i].Time.Before(bucketEnd) || b == n-1); i++ {
			sum += samples[i].Value
			count++
		}
		if count == 0 {
			continue // 这一段没有数据（采集中断），不写，时间上能看出断档
		}
		out = append(out, bucketStart.In(location).Format(layout)+" "+num(round(sum/float64(count))))
	}
	return out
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
			part := fmt.Sprintf("%s 开头 %s（%s）、最新 %s，最小 %s（%s），最大 %s（%s），平均 %s",
				s.Labels, num(*s.First), shortTime(s.FirstAt), num(float64(s.Latest)), num(*s.Min), shortTime(s.MinAt), num(*s.Max), shortTime(s.MaxAt), num(*s.Avg))
			if s.NoData != "" {
				part += "；" + s.NoData
			}
			parts = append(parts, part)
		} else {
			parts = append(parts, fmt.Sprintf("%s = %s", s.Labels, num(float64(s.Latest))))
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
			fmt.Fprintf(&b, "%s：开头 %s（%s），最新 %s，最小 %s（%s），最大 %s（%s），平均 %s，%d 个采样点\n",
				s.Labels, num(*s.First), s.FirstAt, num(float64(s.Latest)), num(*s.Min), s.MinAt, num(*s.Max), s.MaxAt, num(*s.Avg), s.Points)
			if s.NoData != "" {
				fmt.Fprintf(&b, "  %s\n", s.NoData)
			}
			if s.Jump != "" {
				fmt.Fprintf(&b, "  变化最大的一步：%s\n", s.Jump)
			}
			if len(s.Trend) > 0 {
				fmt.Fprintf(&b, "  走势（每段平均）：%s\n", strings.Join(s.Trend, "，"))
			}
		} else {
			fmt.Fprintf(&b, "%s = %s\n", s.Labels, num(float64(s.Latest)))
		}
	}
	if len(list) > maxSeriesForModel {
		fmt.Fprintf(&b, "（只列出前 %d 条，其余未交给模型）\n", maxSeriesForModel)
	}
	return strings.TrimRight(b.String(), "\n")
}

// shortTime 把“2006-01-02 15:04:05”去掉日期和秒，一句话摘要里写短一点（详情里有完整时间）。
func shortTime(full string) string {
	if len(full) == len("2006-01-02 15:04:05") {
		return full[11:16]
	}
	return full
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
	if v == 0 || !isFinite(v) {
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
