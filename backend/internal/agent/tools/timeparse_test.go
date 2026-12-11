package tools

import (
	"testing"
	"time"
)

func TestParseTimeSupportsCommonWritings(t *testing.T) {
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, tokyo)

	cases := map[string]time.Time{
		"":                          now,
		"now":                       now,
		"now-1h":                    now.Add(-time.Hour),
		"now-2d":                    now.Add(-48 * time.Hour),
		"2026-12-07T06:00:00Z":      time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC),
		"2026-12-07 15:00":          now, // 不带时区时按环境时区理解
		"2026-12-06 15:00:00":       now.Add(-24 * time.Hour),
		"2026-12-07T15:00:00+09:00": now,
	}
	for text, want := range cases {
		got, err := parseTime(text, now, tokyo)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseTime(%q) = %v, %v；期望 %v", text, got, err, want)
		}
	}
	if _, err := parseTime("昨天下午", now, tokyo); err == nil {
		t.Error("看不懂的时间应返回错误，让模型换一种写法")
	}
}

func TestAutoStepKeepsAbout120Points(t *testing.T) {
	start := time.Now()
	if step := autoStep(start, start.Add(2*time.Hour)); step != time.Minute {
		t.Errorf("2 小时应自动选 1 分钟步长，得到 %s", step)
	}
	if step := autoStep(start, start.Add(10*time.Minute)); step != 15*time.Second {
		t.Errorf("步长最小 15 秒，得到 %s", step)
	}
}
