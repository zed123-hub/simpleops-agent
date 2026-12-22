package usage

import (
	"context"
	"errors"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
	"testing"
	"time"
)

func TestSummarizeGroupsByModelAndRange(t *testing.T) {
	ctx := context.Background()
	db := storagetest.Gorm(t)
	s := NewService(db)
	now := time.Now()
	add := func(at time.Time, provider, model string, in, out int) {
		t.Helper()
		if err := s.Add(ctx, Record{CreatedAt: at, Provider: provider, Model: model, InputTokens: in, OutputTokens: out, Calls: 1}); err != nil {
			t.Fatal(err)
		}
	}
	add(now.Add(-time.Hour), "DeepSeek", "deepseek-flash", 1000, 100)
	add(now.Add(-2*time.Hour), "DeepSeek", "deepseek-flash", 500, 50)
	add(now.Add(-time.Hour), "Kimi", "kimi-k3", 3000, 10)
	add(now.Add(-48*time.Hour), "Kimi", "kimi-k3", 9000, 900) // 两天前
	add(now, "演示模型", "demo", 0, 0)                            // 没有用量，不记

	all, err := s.Summarize(ctx, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Models) != 2 || all.Models[0].Label != "Kimi · kimi-k3" || all.Total.InputTokens != 13500 || all.Total.Turns != 4 {
		t.Fatalf("全部时间的汇总不对: %+v", all)
	}

	from := now.Add(-24 * time.Hour)
	day, err := s.Summarize(ctx, &from, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(day.Models) != 2 || day.Total.InputTokens != 4500 || day.Total.OutputTokens != 160 {
		t.Fatalf("最近 24 小时的汇总不对: %+v", day)
	}
	// 按总用量从多到少：Kimi 3010 > DeepSeek 1650。
	if day.Models[0].Model != "kimi-k3" || day.Models[1].InputTokens != 1500 || day.Models[1].Turns != 2 {
		t.Fatalf("排序或分组不对: %+v", day.Models)
	}

	// 页面按浏览器时区传时间（例如东京 +09:00），服务器在别的时区，筛选结果应该一样。
	tokyo := from.In(time.FixedZone("JST", 9*3600))
	la := now.Add(time.Minute).In(time.FixedZone("PST", -8*3600))
	zoned, err := s.Summarize(ctx, &tokyo, &la)
	if err != nil || zoned.Total.InputTokens != 4500 {
		t.Fatalf("不同时区的时间段应得到同样的结果，得到 %+v %v", zoned.Total, err)
	}

	if _, err := s.Summarize(ctx, &now, &from); err == nil {
		t.Fatal("开始晚于结束应报错")
	}

	// 输出中途断掉、估算记的用量：照常计入输入输出，另外汇总出估算了多少
	if err := s.Add(ctx, Record{CreatedAt: now, Provider: "Kimi", Model: "kimi-k3", InputTokens: 2000, OutputTokens: 30, Calls: 1, EstimatedTokens: 2030}); err != nil {
		t.Fatal(err)
	}
	withEstimate, err := s.Summarize(ctx, &from, nil)
	if err != nil || withEstimate.Total.EstimatedTokens != 2030 || withEstimate.Models[0].EstimatedTokens != 2030 || withEstimate.Total.InputTokens != 6500 {
		t.Fatalf("估算的部分要单独汇总出来：%+v %v", withEstimate, err)
	}
}

// 按天统计时“一天”按请求的时区划分；周、月合并；参数不对时报错。
func TestTimelineBucketsByLocalDay(t *testing.T) {
	ctx := context.Background()
	db := storagetest.Gorm(t)
	s := NewService(db)
	add := func(at string, model string, in, out int) {
		t.Helper()
		ts, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Add(ctx, Record{CreatedAt: ts, Provider: "DeepSeek", Model: model, InputTokens: in, OutputTokens: out, Calls: 2}); err != nil {
			t.Fatal(err)
		}
	}
	// 2026-12-01 23:30 UTC 在东京已经是 12-02 08:30
	add("2026-12-01T23:30:00Z", "deepseek-flash", 100, 10)
	add("2026-12-02T01:00:00Z", "deepseek-flash", 200, 20)
	add("2026-12-08T03:00:00Z", "deepseek-flash", 400, 40) // 下一周（12-07 是周一）
	add("2026-12-02T05:00:00Z", "deepseek-v4-pro", 50, 5)

	utc, err := s.Timeline(ctx, nil, nil, BucketDay, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(utc.Models) != 2 || utc.Models[0].Model != "deepseek-flash" || len(utc.Models[0].Points) != 3 ||
		utc.Models[0].Points[0].Date != "2026-12-01" || utc.Timezone != "UTC" {
		t.Fatalf("按 UTC 分天不对: %+v", utc)
	}

	tokyo, err := s.Timeline(ctx, nil, nil, BucketDay, "Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	flash := tokyo.Models[0].Points
	if len(flash) != 2 || flash[0].Date != "2026-12-02" || flash[0].InputTokens != 300 || flash[0].Turns != 2 || flash[0].Calls != 4 {
		t.Fatalf("按东京时间分天不对: %+v", flash)
	}

	week, err := s.Timeline(ctx, nil, nil, BucketWeek, "Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	if p := week.Models[0].Points; len(p) != 2 || p[0].Date != "2026-11-30" || p[1].Date != "2026-12-07" {
		t.Fatalf("按周不对（周一开始）: %+v", p)
	}
	month, err := s.Timeline(ctx, nil, nil, BucketMonth, "Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	if p := month.Models[0].Points; len(p) != 1 || p[0].Date != "2026-12-01" || p[0].InputTokens != 700 {
		t.Fatalf("按月不对: %+v", p)
	}

	from, _ := time.Parse(time.RFC3339, "2026-12-05T00:00:00+09:00")
	recent, err := s.Timeline(ctx, &from, nil, BucketDay, "Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	if len(recent.Models) != 1 || len(recent.Models[0].Points) != 1 {
		t.Fatalf("时间段过滤不对: %+v", recent)
	}

	// 按小时：东京 12-02 08:30 和 10:00 两条在不同的小时格子里
	hFrom, _ := time.Parse(time.RFC3339, "2026-12-02T00:00:00+09:00")
	hTo, _ := time.Parse(time.RFC3339, "2026-12-03T00:00:00+09:00")
	hourly, err := s.Timeline(ctx, &hFrom, &hTo, BucketHour, "Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	if p := hourly.Models[0].Points; len(p) != 2 || p[0].Date != "2026-12-02 08:00" || p[1].Date != "2026-12-02 10:00" || p[1].InputTokens != 200 {
		t.Fatalf("按小时不对: %+v", p)
	}
	if p := hourly.Models[1].Points; len(p) != 1 || p[0].Date != "2026-12-02 14:00" {
		t.Fatalf("按小时（第二个模型）不对: %+v", p)
	}
	// 按小时不给开始时间、或者超过 MaxHourRange 都要报错
	if _, err := s.Timeline(ctx, nil, &hTo, BucketHour, "Asia/Tokyo"); !errors.Is(err, ErrHourRangeTooLong) {
		t.Fatalf("按小时没给开始时间应报错，得到 %v", err)
	}
	longFrom := hTo.Add(-33 * 24 * time.Hour)
	if _, err := s.Timeline(ctx, &longFrom, &hTo, BucketHour, "Asia/Tokyo"); !errors.Is(err, ErrHourRangeTooLong) {
		t.Fatalf("按小时超过 31 天应报错，得到 %v", err)
	}

	if _, err := s.Timeline(ctx, nil, nil, "year", ""); !errors.Is(err, ErrInvalidBucket) {
		t.Fatalf("粒度不对应报错，得到 %v", err)
	}
	if _, err := s.Timeline(ctx, nil, nil, BucketDay, "Mars/Base'; drop table x"); !errors.Is(err, ErrInvalidTimezone) {
		t.Fatalf("时区不对应报错，得到 %v", err)
	}
}
