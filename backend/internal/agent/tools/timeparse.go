package tools

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// parseTime 把模型给出的时间文字转换成 time.Time。支持的写法：
//
//	"now"、""                  —— 现在
//	"now-1h"、"now-30m"、"now-2d" —— 相对现在往前推（单位 s/m/h/d/w）
//	"2026-12-07T15:00:00+09:00" —— RFC3339，带时区
//	"2026-12-07 15:00"、"2026-12-07 15:00:00" —— 不带时区时按环境时区理解
func parseTime(text string, now time.Time, location *time.Location) (time.Time, error) {
	text = strings.TrimSpace(text)
	if text == "" || text == "now" {
		return now, nil
	}

	if strings.HasPrefix(text, "now-") {
		duration, err := parseDuration(strings.TrimPrefix(text, "now-"))
		if err != nil {
			return time.Time{}, err
		}
		return now.Add(-duration), nil
	}

	if t, err := time.Parse(time.RFC3339, text); err == nil {
		return t, nil
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, text, location); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("看不懂时间 %q，请用 RFC3339（如 2026-12-07T15:00:00+09:00）或 now-1h 这样的写法", text)
}

// parseDuration 解析时长，在 Go 标准写法（如 90s、1h30m）基础上增加 d（天）和 w（周）。
func parseDuration(text string) (time.Duration, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0, fmt.Errorf("时长为空")
	}
	unit := text[len(text)-1]
	if unit == 'd' || unit == 'w' {
		n, err := strconv.Atoi(text[:len(text)-1])
		if err != nil || n < 0 {
			return 0, fmt.Errorf("看不懂时长 %q", text)
		}
		days := n
		if unit == 'w' {
			days = n * 7
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(text)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("看不懂时长 %q，请用 30s、5m、1h 这样的写法", text)
	}
	return d, nil
}

// autoStep 根据查询时间段自动选择采样间隔：大约取 120 个点，最小 15 秒。
// 点太多模型读不过来，太少又看不出变化。
func autoStep(start, end time.Time) time.Duration {
	step := end.Sub(start) / 120
	if step < 15*time.Second {
		step = 15 * time.Second
	}
	return step.Round(time.Second)
}
