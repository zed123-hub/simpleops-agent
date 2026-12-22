package tools

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/connector/prometheus"
)

// 多条序列共同的标签只写一次（common），每条序列只写不一样的标签；只有一条序列时照原样写全。
func TestSummarizeSeriesFactorsOutCommonLabels(t *testing.T) {
	at := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	sample := func(v float64) []prometheus.Sample { return []prometheus.Sample{{Time: at, Value: v}} }
	base := map[string]string{"job": "prometheus", "namespace": "monitoring", "pod": "prometheus-0"}
	with := func(group string) map[string]string {
		labels := map[string]string{"rule_group": group}
		for k, v := range base {
			labels[k] = v
		}
		return labels
	}
	series := []prometheus.Series{
		{Labels: with("web-host"), Samples: sample(0)},
		{Labels: with("web-platform"), Samples: sample(3)},
		{Labels: map[string]string{"job": "other"}, Samples: nil}, // 没有采样点的不参与
	}
	common, list := summarizeSeries(series, time.UTC, window{})
	if common != `{job="prometheus", namespace="monitoring", pod="prometheus-0"}` {
		t.Fatalf("共同标签不对：%s", common)
	}
	if len(list) != 2 || list[0].Labels != `{rule_group="web-platform"}` || list[1].Labels != `{rule_group="web-host"}` {
		t.Fatalf("每条序列只应写不一样的标签（按最新值排序）：%+v", list)
	}
	detail := describeDetail(common, list, false, 0)
	if !strings.Contains(detail, "各条序列共同的标签："+common) || !strings.Contains(detail, `{rule_group="web-host"} = 0`) {
		t.Fatalf("来源详情里要写出共同标签：%s", detail)
	}

	common, list = summarizeSeries(series[:1], time.UTC, window{})
	if common != "" || list[0].Labels != `{job="prometheus", namespace="monitoring", pod="prometheus-0", rule_group="web-host"}` {
		t.Fatalf("只有一条序列时应照原样写全：common=%q labels=%s", common, list[0].Labels)
	}
}

// 区间查询要能看出曲线形状：开头值、最低/最高出现的时间、变化最大的一步、按时间均匀取的走势。
func TestSummarizeSeriesRangeShape(t *testing.T) {
	start := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	var samples []prometheus.Sample
	// 60 个点（每分钟一个）：前 30 分钟平稳在 10，15:30 突然跳到 80，之后慢慢回落；中间一个 NaN 不参与统计
	for i := 0; i < 60; i++ {
		v := 10.0
		if i >= 30 {
			v = 80 - float64(i-30)
		}
		if i == 5 {
			v = math.NaN()
		}
		samples = append(samples, prometheus.Sample{Time: start.Add(time.Duration(i) * time.Minute), Value: v})
	}
	_, list := summarizeSeries([]prometheus.Series{{Labels: map[string]string{"instance": "web-01"}, Samples: samples}}, time.UTC, window{})
	s := list[0]
	if *s.First != 10 || s.Latest != 51 || *s.Min != 10 || *s.Max != 80 || s.MaxAt != "2026-12-19 15:30:00" || s.MinAt != "2026-12-19 15:00:00" {
		t.Fatalf("开头/最新/最小/最大不对：%+v", s)
	}
	if s.Jump != "15:29 → 15:30 +70（10 → 80）" {
		t.Fatalf("变化最大的一步不对：%q", s.Jump)
	}
	if len(s.Trend) != trendPointsFew || s.Trend[0] != "15:00 10" || !strings.HasPrefix(s.Trend[6], "15:2") {
		t.Fatalf("走势应该是 %d 段、从 15:00 开始：%v", trendPointsFew, s.Trend)
	}
	detail := describeDetail("", list, true, time.Minute)
	if !strings.Contains(detail, "变化最大的一步：15:29 → 15:30 +70") || !strings.Contains(detail, "走势（每段平均）：15:00 10，") {
		t.Fatalf("来源详情里要写出变化最大的一步和走势：%s", detail)
	}

	// 跨天的时间段，走势里的时间带上日期；点数少于走势段数时就是原始点
	short := []prometheus.Sample{{Time: start, Value: 1}, {Time: start.Add(24 * time.Hour), Value: 2}}
	_, list = summarizeSeries([]prometheus.Series{{Labels: map[string]string{"instance": "web-01"}, Samples: short}}, time.UTC, window{})
	if len(list[0].Trend) != 2 || list[0].Trend[1] != "12-20 15:00 2" {
		t.Fatalf("跨天要带日期、点少时列原始点：%v", list[0].Trend)
	}
	// 序列多于 3 条时走势少取几个点
	var many []prometheus.Series
	for i := 0; i < 4; i++ {
		many = append(many, prometheus.Series{Labels: map[string]string{"instance": fmt.Sprint("web-0", i)}, Samples: samples})
	}
	_, list = summarizeSeries(many, time.UTC, window{})
	if len(list[0].Trend) != trendPointsMany {
		t.Fatalf("序列多时走势取 %d 个点：%v", trendPointsMany, list[0].Trend)
	}
}

// 真遇到过：问“过去 6 小时”的内存，机器 14:22 才开机。要写出第一个点的时间和前面没有数据的那一段，
// 中间断了一段也要写出来；不知道时间段（日志条数）时不找。
func TestSummarizeSeriesReportsNoData(t *testing.T) {
	loc := time.UTC
	start := time.Date(2026, 12, 20, 9, 35, 0, 0, loc)
	end := start.Add(6 * time.Hour)
	var samples []prometheus.Sample
	for ts := time.Date(2026, 12, 20, 14, 22, 0, 0, loc); !ts.After(end); ts = ts.Add(30 * time.Second) {
		if ts.After(time.Date(2026, 12, 20, 15, 0, 0, 0, loc)) && ts.Before(time.Date(2026, 12, 20, 15, 10, 0, 0, loc)) {
			continue // 15:00–15:10 采集中断
		}
		samples = append(samples, prometheus.Sample{Time: ts, Value: 64})
	}
	series := []prometheus.Series{{Labels: map[string]string{"instance": "worker-1"}, Samples: samples}}
	_, list := summarizeSeries(series, loc, window{start: start, end: end, step: fineStep(start, end)})
	s := list[0]
	if s.FirstAt != "2026-12-20 14:22:00" {
		t.Fatalf("应写出第一个点的时间：%q", s.FirstAt)
	}
	if !strings.Contains(s.NoData, "09:35–14:22 没有数据（4 小时 47 分）") || !strings.Contains(s.NoData, "15:00–15:10 没有数据（10 分钟）") {
		t.Fatalf("应写出开头和中间没有数据的部分：%q", s.NoData)
	}
	if strings.Count(s.NoData, "没有数据") != 2 {
		t.Fatalf("结尾有数据，不该写：%q", s.NoData)
	}
	if !strings.Contains(describeSummaries(list, true), "开头 64（14:22）") {
		t.Fatalf("摘要里开头值要带时间：%s", describeSummaries(list, true))
	}
	_, list = summarizeSeries(series, loc, window{})
	if list[0].NoData != "" {
		t.Fatalf("不知道时间段时不找：%q", list[0].NoData)
	}
}

// 按约 1000 个点取：6 小时是 22 秒一个点，模型写了 5m 也按 22 秒取（两点之间的尖峰不漏）；写了更细的照用。
func TestFineStep(t *testing.T) {
	start := time.Date(2026, 12, 20, 9, 35, 0, 0, time.UTC)
	if got := fineStep(start, start.Add(6*time.Hour)); got != 22*time.Second {
		t.Fatalf("6 小时应 22 秒一个点：%s", got)
	}
	if got := fineStep(start, start.Add(time.Hour)); got != 15*time.Second {
		t.Fatalf("最细 15 秒：%s", got)
	}
}

// rate、increase 算出 0 时提醒模型这些函数看不到的变化；别的查询、不是 0 时不提醒。
func TestCounterNote(t *testing.T) {
	zero, one := 0.0, 1.0
	cases := []struct {
		name      string
		promql    string
		summaries []seriesSummary
		want      bool
	}{
		{"increase 为 0", `sum(increase(http_requests_total{code=~"5.."}[1h]))`, []seriesSummary{{Latest: 0}}, true},
		{"rate 区间最低为 0", `rate(errors_total[5m])`, []seriesSummary{{Latest: 2, Min: &zero}}, true},
		{"increase 不为 0", `increase(errors_total[1h])`, []seriesSummary{{Latest: 3, Min: &one}}, false},
		{"普通指标为 0", `node_load1`, []seriesSummary{{Latest: 0}}, false},
		{"名字里带 rate 不算", `error_rate_total`, []seriesSummary{{Latest: 0}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			note := counterNote(c.promql, c.summaries)
			if got := note != ""; got != c.want {
				t.Fatalf("counterNote = %q, 想要提醒 = %v", note, c.want)
			}
			if c.want && !strings.Contains(note, "不能证明没发生") {
				t.Fatalf("提醒里应说明 0 不能证明没发生：%q", note)
			}
		})
	}
}
