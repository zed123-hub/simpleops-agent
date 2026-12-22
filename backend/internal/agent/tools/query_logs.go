package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cloudwego/eino/components/tool"

	"github.com/zed123-hub/simpleops-agent/internal/connector/prometheus"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/logsource"
	"github.com/zed123-hub/simpleops-agent/internal/secretref"
	"github.com/zed123-hub/simpleops-agent/internal/sensitive"
)

// 查询日志的共用防护：不管底下是哪种日志系统，都在这里统一限时间段、限行数、打码、归并。
const (
	logFetchLimit     = 500                // 最多取多少行（取最新的）
	logMaxRange       = 7 * 24 * time.Hour // 最长查多少天
	logDefaultRange   = time.Hour          // 没填开始时间时查最近多久
	logMaxLabelValues = 20                 // 查不到时，每个标签最多列出多少个值
	logMaxHintLabels  = 3                  // 查不到时，最多替几个标签列出值
)

// NameQueryLogs 是查询日志的工具名。环境里登记了日志来源（目前是 loki 类型）才提供（见 toolset.go）。
const NameQueryLogs = "query_logs"

// queryLogsInput 是 query_logs 的参数（字段说明会原样告诉模型）。
type queryLogsInput struct {
	Labels   map[string]string `json:"labels,omitempty"`
	Contains []string          `json:"contains,omitempty"`
	Level    string            `json:"level,omitempty"`
	Mode     string            `json:"mode,omitempty"`
	Query    string            `json:"query,omitempty"`
	Start    string            `json:"start,omitempty"`
	End      string            `json:"end,omitempty"`
	SourceID string            `json:"source_id,omitempty"`
	Title    string            `json:"title,omitempty"`
	// Environment 为空是当前环境（crossenv.go）
	Environment string `json:"environment,omitempty"`
}

// newQueryLogsTool 创建“查询日志”工具。
func newQueryLogsTool(rc *runContext) (tool.BaseTool, error) {
	return inferTool(NameQueryLogs, nil,
		func(ctx context.Context, in queryLogsInput) (Output, error) {
			there, denied := rc.enter(ctx, in.Environment, NameQueryLogs, evidence.Evidence{
				Kind: evidence.KindLogs, Title: firstNonEmpty(in.Title, "查询日志"), Query: in.Query})
			if denied != nil {
				return *denied, nil
			}
			return there.done(ctx, NameQueryLogs, there.queryLogs(ctx, in), logsAuditQuery(in)), nil
		})
}

// queryLogs 执行查询并留下证据。无论成功失败都返回 Output，不中断对话。
func (rc *runContext) queryLogs(ctx context.Context, in queryLogsInput) Output {
	now := time.Now()
	item := evidence.Evidence{Kind: evidence.KindLogs, Title: firstNonEmpty(in.Title, "查询日志")}
	fail := func(status evidence.Status, err error) Output {
		item.Status, item.Error, item.Summary = status, err.Error(), "查询未完成："+err.Error()
		return rc.record(item, nil)
	}

	// 第一步：找到要查的日志来源（只能是本环境登记过的）。
	mw, err := rc.deps.Inventory.LogSource(rc.scope, in.SourceID)
	if err != nil {
		item.Target = rc.scope.String()
		return fail(evidence.StatusError, err)
	}
	item.Target = rc.scope.ResourceRef(mw.ID)

	// 第二步：解析时间，默认最近 1 小时，最长 7 天。
	end, err := parseTime(in.End, now, rc.location)
	if err != nil {
		return fail(evidence.StatusError, err)
	}
	start := end.Add(-logDefaultRange)
	if strings.TrimSpace(in.Start) != "" {
		if start, err = parseTime(in.Start, now, rc.location); err != nil {
			return fail(evidence.StatusError, err)
		}
	}
	if !start.Before(end) {
		return fail(evidence.StatusError, fmt.Errorf("开始时间必须早于结束时间"))
	}
	if end.Sub(start) > logMaxRange {
		return fail(evidence.StatusError, fmt.Errorf("时间段最长 7 天，请缩短"))
	}
	item.RangeStart, item.RangeEnd = &start, &end

	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	if mode != "" && mode != "lines" && mode != "count" {
		return fail(evidence.StatusError, fmt.Errorf("mode 只能是 lines 或 count"))
	}
	step := autoStep(start, end)
	q := logsource.Query{
		Labels: in.Labels, Contains: in.Contains, Level: in.Level, Native: in.Query, Count: mode == "count",
		Start: start, End: end, Limit: logFetchLimit, Step: step,
	}
	item.Query = describeLogQuery(q)

	// 第三步：查询。
	source, err := rc.logSource(mw)
	if err != nil {
		return fail(evidence.StatusError, err)
	}
	result, err := source.Search(ctx, q)
	if result.Executed != "" {
		item.Query = result.Executed // 来源里写实际执行的原生语句，人可以拿去日志系统核对
		item.Link, item.LinkLabel = rc.logSourceLink(mw, source, result.Executed, start, end)
	}
	if err != nil {
		return fail(evidence.StatusError, err)
	}

	// 第四步：整理结果（共用的打码、归并、限行数）。
	if result.IsLines {
		return rc.logLines(ctx, source, item, result, q)
	}
	return rc.logCounts(item, result, step)
}

// describeLogQuery 在翻译成原生语句之前（例如条件不对没能翻译）用一句话记下查询条件。
func describeLogQuery(q logsource.Query) string {
	if strings.TrimSpace(q.Native) != "" {
		return q.Native
	}
	parts := []string{fmt.Sprintf("标签 %s", formatLabels(q.Labels))}
	if len(q.Contains) > 0 {
		parts = append(parts, "包含 "+strings.Join(q.Contains, "、"))
	}
	if q.Level != "" {
		parts = append(parts, "级别 "+q.Level)
	}
	return strings.Join(parts, "，")
}

// logLines 整理日志行：打码、归并成模式、附上最近的原文。
func (rc *runContext) logLines(ctx context.Context, source logsource.Source, item evidence.Evidence, result logsource.Result,
	q logsource.Query) Output {
	lines := make([]logLine, 0, len(result.Lines))
	masked := 0
	for _, l := range result.Lines {
		stream, _ := sensitive.MaskSecrets(formatLabels(l.Labels))
		text, n := cleanLogLine(l.Text)
		masked += n
		lines = append(lines, logLine{Time: l.Time, Stream: stream, Line: text, Level: logLevelOf(l.Labels, text)})
	}
	if len(lines) == 0 {
		item.Status = evidence.StatusEmpty
		item.Summary = "查询成功，但这段时间没有匹配的日志（标签写错、条件太严，或这段时间确实没有）"
		data := map[string]any{"query_type": "lines", "lines": 0}
		if hints := rc.logHints(ctx, source, q); hints != nil {
			data["available_labels"] = hints
			item.Detail = describeHints(hints)
		}
		return rc.record(item, data)
	}

	limited := len(lines) >= logFetchLimit
	sum := summarizeLogs(lines, rc.location)
	sum.Masked = masked
	item.Status = evidence.StatusOK
	item.Summary = describeLogSummary(sum, limited, logFetchLimit)
	item.Detail = truncate(describeLogDetail(sum, limited, logFetchLimit), 6000)
	data := map[string]any{"query_type": "lines", "limited": limited, "summary": sum}
	if limited {
		data["note"] = fmt.Sprintf("只取了这段时间最新的 %d 行，次数只是这些行里的次数；要统计整段时间用 mode=count，要看更早的就缩短时间段或加条件", logFetchLimit)
	}
	return rc.record(item, data)
}

// logCounts 整理统计结果，和 Prometheus 的区间查询一样给每条序列的开头、最新、最小、最大、平均、变化最大的一步和走势。
func (rc *runContext) logCounts(item evidence.Evidence, result logsource.Result, step time.Duration) Output {
	series := make([]prometheus.Series, 0, len(result.Series))
	for _, s := range result.Series {
		ps := prometheus.Series{Labels: s.Labels}
		for _, p := range s.Samples {
			ps.Samples = append(ps.Samples, prometheus.Sample{Time: p.Time, Value: p.Value})
		}
		series = append(series, ps)
	}
	if len(series) == 0 {
		item.Status = evidence.StatusEmpty
		item.Summary = "查询成功，但这段时间没有符合条件的日志"
		return rc.record(item, map[string]any{"query_type": "count", "series": []seriesSummary{}})
	}
	// 不找“没有数据”的部分：日志条数的序列在没有匹配日志的时间本来就没有点，不是采集中断
	common, summaries := summarizeSeries(series, rc.location, window{})
	common, _ = sensitive.MaskSecrets(common)
	for i := range summaries {
		summaries[i].Labels, _ = sensitive.MaskSecrets(summaries[i].Labels)
	}
	item.Status = evidence.StatusOK
	item.Summary = describeSummaries(summaries, true)
	item.Detail = truncate(describeDetail(common, summaries, true, step), 4000)
	data := map[string]any{
		"query_type": "count", "step": step.String(), "series_total": len(series), "series": capSummaries(summaries),
	}
	if common != "" {
		data["common_labels"] = common
	}
	return rc.record(item, data)
}

// logHints 查不到时列出这段时间有哪些标签，以及查询里用到的标签有哪些值。只是辅助，出错就不附。
func (rc *runContext) logHints(ctx context.Context, source logsource.Source, q logsource.Query) map[string]any {
	var names []string
	for name := range q.Labels {
		if len(names) < logMaxHintLabels {
			names = append(names, name)
		}
	}
	hints, err := source.Hints(ctx, q.Start, q.End, names)
	if err != nil || len(hints.Names) == 0 {
		return nil
	}
	out := map[string]any{"names": hints.Names}
	values := map[string][]string{}
	for name, vals := range hints.Values {
		for i := range vals {
			vals[i], _ = sensitive.MaskSecrets(vals[i])
		}
		if len(vals) > logMaxLabelValues {
			vals = append(vals[:logMaxLabelValues], fmt.Sprintf("……共 %d 个", len(vals)))
		}
		values[name] = vals
	}
	if len(values) > 0 {
		out["values"] = values
	}
	return out
}

// describeHints 把可用标签写进来源详情，人也能看到 Agent 据此改了查询。
func describeHints(hints map[string]any) string {
	var b strings.Builder
	if names, ok := hints["names"].([]string); ok {
		fmt.Fprintf(&b, "这段时间日志里有这些标签：%s\n", strings.Join(names, "、"))
	}
	if values, ok := hints["values"].(map[string][]string); ok {
		for name, vals := range values {
			if len(vals) == 0 {
				fmt.Fprintf(&b, "%s 这段时间没有任何值\n", name)
				continue
			}
			fmt.Fprintf(&b, "%s 的值：%s\n", name, strings.Join(vals, "、"))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// logSource 根据登记信息创建适配器，凭据在这里才从引用中读取。
func (rc *runContext) logSource(mw *inventory.Middleware) (logsource.Source, error) {
	cfg := logsource.Config{Type: mw.Type, URL: mw.URL, TenantID: mw.TenantID, Timeout: rc.deps.LogTimeout}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	switch mw.Auth.Method {
	case "basic":
		password, err := secretref.Resolve(mw.Auth.CredentialRef)
		if err != nil {
			return nil, err
		}
		cfg.Username, cfg.Password = mw.Auth.Username, password
	case "bearer":
		token, err := secretref.Resolve(mw.Auth.CredentialRef)
		if err != nil {
			return nil, err
		}
		cfg.BearerToken = token
	}
	return logsource.New(cfg)
}

// logSourceLink 生成证据旁边“在 … 中打开”的链接（已选好时间段）：
// 登记了 link_template 就按模板生成；否则登记了 grafana_link、且这种日志系统在 Grafana 里有对应的数据源类型时用 Explore。
func (rc *runContext) logSourceLink(mw *inventory.Middleware, source logsource.Source, native string, start, end time.Time) (string, string) {
	return rc.deps.Inventory.SourceLink(rc.scope, mw, source.ExploreType(), native, start, end)
}
