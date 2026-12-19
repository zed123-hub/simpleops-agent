package tools

import (
	"strings"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/connector/prometheus"
)

// 多条序列共同的标签只写一次（common），每条序列只写不一样的标签；只有一条序列时照原样写全。
func TestSummarizeSeriesFactorsOutCommonLabels(t *testing.T) {
	at := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	sample := func(v float64) []prometheus.Sample { return []prometheus.Sample{{Time: at, Value: v}} }
	base := map[string]string{"job": "kps-prometheus", "namespace": "monitoring", "pod": "prometheus-kps-0"}
	with := func(group string) map[string]string {
		labels := map[string]string{"rule_group": group}
		for k, v := range base {
			labels[k] = v
		}
		return labels
	}
	series := []prometheus.Series{
		{Labels: with("demoshop-host"), Samples: sample(0)},
		{Labels: with("demoshop-platform"), Samples: sample(3)},
		{Labels: map[string]string{"job": "other"}, Samples: nil}, // 没有采样点的不参与
	}
	common, list := summarizeSeries(series, time.UTC)
	if common != `{job="kps-prometheus", namespace="monitoring", pod="prometheus-kps-0"}` {
		t.Fatalf("共同标签不对：%s", common)
	}
	if len(list) != 2 || list[0].Labels != `{rule_group="demoshop-platform"}` || list[1].Labels != `{rule_group="demoshop-host"}` {
		t.Fatalf("每条序列只应写不一样的标签（按最新值排序）：%+v", list)
	}
	detail := describeDetail(common, list, false, 0)
	if !strings.Contains(detail, "各条序列共同的标签："+common) || !strings.Contains(detail, `{rule_group="demoshop-host"} = 0`) {
		t.Fatalf("来源详情里要写出共同标签：%s", detail)
	}

	common, list = summarizeSeries(series[:1], time.UTC)
	if common != "" || list[0].Labels != `{job="kps-prometheus", namespace="monitoring", pod="prometheus-kps-0", rule_group="demoshop-host"}` {
		t.Fatalf("只有一条序列时应照原样写全：common=%q labels=%s", common, list[0].Labels)
	}
}
