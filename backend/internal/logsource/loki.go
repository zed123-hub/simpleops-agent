package logsource

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/connector/loki"
)

// lokiSource 是 Grafana Loki 的适配器：把统一的查询条件翻译成 LogQL，经 connector/loki 只读查询。
type lokiSource struct {
	client *loki.Client
}

func newLoki(cfg Config) (Source, error) {
	auth := loki.Auth{Username: cfg.Username, Password: cfg.Password, BearerToken: cfg.BearerToken}
	return &lokiSource{client: loki.NewClient(cfg.URL, auth, cfg.TenantID, cfg.Timeout)}, nil
}

func (s *lokiSource) Dialect() string     { return "LogQL" }
func (s *lokiSource) ExploreType() string { return "loki" }

// Search 翻译并执行查询。
func (s *lokiSource) Search(ctx context.Context, q Query) (Result, error) {
	logQL, err := BuildLogQL(q)
	if err != nil {
		return Result{}, err
	}
	out := Result{Executed: logQL}
	res, err := s.client.QueryRange(ctx, logQL, q.Start, q.End, q.Limit, q.Step)
	if err != nil {
		return out, err
	}
	out.IsLines = res.IsLogs()
	for _, st := range res.Streams {
		for _, e := range st.Entries {
			out.Lines = append(out.Lines, Line{Time: e.Time, Labels: st.Labels, Text: e.Line})
		}
	}
	for _, se := range res.Series {
		series := Series{Labels: se.Labels}
		for _, p := range se.Samples {
			series.Samples = append(series.Samples, Sample{Time: p.Time, Value: p.Value})
		}
		out.Series = append(out.Series, series)
	}
	return out, nil
}

// Hints 列出标签名和指定标签的值。
func (s *lokiSource) Hints(ctx context.Context, start, end time.Time, names []string) (Hints, error) {
	all, err := s.client.Labels(ctx, start, end)
	if err != nil {
		return Hints{}, err
	}
	hints := Hints{Names: all, Values: map[string][]string{}}
	for _, name := range names {
		values, err := s.client.LabelValues(ctx, name, start, end)
		if err != nil {
			continue
		}
		hints.Values[name] = values
	}
	return hints, nil
}

// reLabelName 是 Loki 标签名的写法。
var reLabelName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// 级别过滤用的正则：错误类关键字；警告级别再加上 warn / warning。
const (
	lokiErrorWords = `error|err|fatal|panic|crit|critical|emerg|exception|traceback`
	lokiWarnWords  = `warn|warning`
)

// BuildLogQL 把统一的查询条件翻译成 LogQL：
//
//	{host="web-01", app="api"} |~ "(?i)timeout" |~ "(?i)\\b(error|...)\\b"
//
// 关键字按字面匹配、不区分大小写；统计时外面再包一层
// sum by (host, app) (count_over_time(... [5m]))。
func BuildLogQL(q Query) (string, error) {
	if native := strings.TrimSpace(q.Native); native != "" {
		return native, nil
	}
	if len(q.Labels) == 0 {
		return "", fmt.Errorf("至少要给一个标签条件（例如 host、app），Loki 不允许不带标签查全部日志；也可以直接写 LogQL")
	}
	keys := make([]string, 0, len(q.Labels))
	for k := range q.Labels {
		if !reLabelName.MatchString(k) {
			return "", fmt.Errorf("标签名 %q 写法不对（只能用字母、数字和下划线，不能以数字开头）", k)
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	matchers := make([]string, 0, len(keys))
	for _, k := range keys {
		matchers = append(matchers, k+"="+strconv.Quote(q.Labels[k]))
	}
	var b strings.Builder
	b.WriteString("{" + strings.Join(matchers, ", ") + "}")
	for _, kw := range q.Contains {
		if kw = strings.TrimSpace(kw); kw != "" {
			b.WriteString(" |~ " + strconv.Quote("(?i)"+regexp.QuoteMeta(kw)))
		}
	}
	switch strings.ToLower(strings.TrimSpace(q.Level)) {
	case "":
	case "error":
		b.WriteString(" |~ " + strconv.Quote(`(?i)\b(`+lokiErrorWords+`)\b`))
	case "warn", "warning":
		b.WriteString(" |~ " + strconv.Quote(`(?i)\b(`+lokiErrorWords+`|`+lokiWarnWords+`)\b`))
	default:
		return "", fmt.Errorf("level 只能是 error 或 warn，不能是 %q", q.Level)
	}
	expr := b.String()
	if !q.Count {
		return expr, nil
	}
	step := q.Step
	if step <= 0 {
		step = time.Minute
	}
	window := fmt.Sprintf("%ds", int(step.Round(time.Second).Seconds()))
	return fmt.Sprintf("sum by (%s) (count_over_time(%s [%s]))", strings.Join(keys, ", "), expr, window), nil
}
