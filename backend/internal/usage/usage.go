// Package usage 记录每轮对话消耗的 token，并按模型汇总，给“设定 › 用量”的柱状图用。
//
// 为什么单独建表，而不是直接从消息里统计？会话可以删除，删了消息用量也就没了；
// 用量是“花了多少钱”的依据，应该一直留着。所以每轮对话结束时另外记一条，删会话不影响它。
package usage

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"
)

// Record 是一轮对话的用量（表 token_usage）。只追加，不修改。
type Record struct {
	ID        uint      `gorm:"primaryKey"`
	CreatedAt time.Time `gorm:"index"`
	// ModelID 是当时用的模型配置编号（模型配置删掉后记录仍保留）。
	ModelID uint
	// Provider 和 Model 是厂商名和模型名，汇总时按这两项分组（同一个模型配了两个 key 也算一个）。
	Provider string `gorm:"index:idx_usage_model"`
	Model    string `gorm:"index:idx_usage_model"`
	// 来自哪个项目环境的哪个会话；Kind 是 chat（网页对话）或 incident（故障调查）。
	ProjectID      string
	Environment    string
	ConversationID uint `gorm:"index"`
	Kind           string
	InputTokens    int
	OutputTokens   int
	Calls          int // 这一轮调用了几次模型
	// EstimatedTokens 是输入、输出里估算的部分：输出读到一半断掉的调用拿不到厂商的用量，按发出去的内容估算（agent/failed_usage.go）。
	EstimatedTokens int
}

// TableName 指定表名。
func (Record) TableName() string { return "token_usage" }

// Service 读写用量记录。
type Service struct {
	db *gorm.DB
}

// NewService 创建服务。
func NewService(db *gorm.DB) *Service {
	return &Service{db: db}
}

// Add 记一轮的用量。输入输出都是 0（模型没报告用量，例如演示模型）时不记。
//
// 时间一律按 UTC 存（列是 timestamptz，存的是绝对时间）；页面按各自的时区显示。
func (s *Service) Add(ctx context.Context, r Record) error {
	if r.InputTokens == 0 && r.OutputTokens == 0 {
		return nil
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now()
	}
	r.CreatedAt = r.CreatedAt.UTC()
	if err := s.db.WithContext(ctx).Create(&r).Error; err != nil {
		return fmt.Errorf("记录 token 用量失败: %w", err)
	}
	return nil
}

// ModelUsage 是一个模型在时间段内的用量。
type ModelUsage struct {
	Label        string `json:"label"` // “厂商 · 模型”，柱状图的横轴名字
	Provider     string `json:"provider"`
	Model        string `json:"model"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	Turns        int64  `json:"turns"` // 几轮对话
	Calls        int64  `json:"calls"` // 调用了几次模型
	// EstimatedTokens 是上面输入、输出里估算的部分（输出中途断掉、厂商没报用量的调用），没有时为 0。
	EstimatedTokens int64 `json:"estimated_tokens"`
}

// Summary 是一个时间段的用量汇总。
type Summary struct {
	From   *time.Time   `json:"from,omitempty"` // 为空表示不限
	To     *time.Time   `json:"to,omitempty"`
	Models []ModelUsage `json:"models"` // 按总用量从多到少
	Total  ModelUsage   `json:"total"`
}

// ErrInvalidRange 表示时间段不对（开始晚于结束）。
var ErrInvalidRange = errors.New("开始时间不能晚于结束时间")

// Summarize 按模型汇总 [from, to) 时间段内的用量；from 或 to 为空表示那一头不限。
func (s *Service) Summarize(ctx context.Context, from, to *time.Time) (Summary, error) {
	if from != nil && to != nil && from.After(*to) {
		return Summary{}, ErrInvalidRange
	}
	query := s.db.WithContext(ctx).Model(&Record{})
	if from != nil {
		query = query.Where("created_at >= ?", from.UTC())
	}
	if to != nil {
		query = query.Where("created_at < ?", to.UTC())
	}
	var rows []ModelUsage
	err := query.Select("provider, model, SUM(input_tokens) AS input_tokens, SUM(output_tokens) AS output_tokens, " +
		"COUNT(*) AS turns, SUM(calls) AS calls, SUM(estimated_tokens) AS estimated_tokens").
		Group("provider, model").Scan(&rows).Error
	if err != nil {
		return Summary{}, fmt.Errorf("统计 token 用量失败: %w", err)
	}

	summary := Summary{From: from, To: to, Models: rows, Total: ModelUsage{Label: "合计"}}
	for i := range summary.Models {
		m := &summary.Models[i]
		m.Label = label(m.Provider, m.Model)
		summary.Total.InputTokens += m.InputTokens
		summary.Total.OutputTokens += m.OutputTokens
		summary.Total.Turns += m.Turns
		summary.Total.Calls += m.Calls
		summary.Total.EstimatedTokens += m.EstimatedTokens
	}
	sort.SliceStable(summary.Models, func(i, j int) bool {
		a, b := summary.Models[i], summary.Models[j]
		if a.InputTokens+a.OutputTokens != b.InputTokens+b.OutputTokens {
			return a.InputTokens+a.OutputTokens > b.InputTokens+b.OutputTokens
		}
		return a.Label < b.Label
	})
	if summary.Models == nil {
		summary.Models = []ModelUsage{}
	}
	return summary, nil
}

// label 是“厂商 · 模型”，厂商为空或和模型名相同时只写模型名。
func label(provider, model string) string {
	if provider == "" || provider == model {
		return model
	}
	return provider + " · " + model
}

// —— 按天 / 周 / 月的用量（“设定 › 用量”每个模型的折叠卡片里画图、导出 CSV 用） ——

// Bucket 是统计粒度。
type Bucket string

const (
	BucketHour  Bucket = "hour" // 只能查 MaxHourRange 以内（页面“详情”里看某几天的高峰）
	BucketDay   Bucket = "day"
	BucketWeek  Bucket = "week" // 周一开始（PostgreSQL date_trunc 的周）
	BucketMonth Bucket = "month"
)

// ErrInvalidBucket 表示粒度不是 hour / day / week / month。
var ErrInvalidBucket = errors.New("粒度只能是 hour、day、week 或 month")

// MaxHourRange 是按小时统计时最长能查的时间段。页面限 31 天（约 744 个格子，再长图上挤不下，也没必要），
// 这里多留一天余量，免得夏令时切换、浏览器和服务器时钟差一点就被拒。
const MaxHourRange = 32 * 24 * time.Hour

// ErrHourRangeTooLong 表示按小时统计时没给开始时间，或者时间段超过 MaxHourRange。
var ErrHourRangeTooLong = errors.New("按小时最多查 31 天，请缩短日期范围")

// ErrInvalidTimezone 表示时区名不认识（不是 IANA 时区，例如 Asia/Tokyo）。
var ErrInvalidTimezone = errors.New("不认识的时区")

// Point 是一个模型在一个时间格子里的用量。Date 是格子的开始（按请求的时区算）：
// 按天 / 周 / 月是那一格的第一天 YYYY-MM-DD，按小时是 YYYY-MM-DD HH:00。
type Point struct {
	Date         string `json:"date"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	Turns        int64  `json:"turns"`
	Calls        int64  `json:"calls"`
}

// ModelSeries 是一个模型的按时间用量。只列有用量的格子，没有用量的日子由页面补 0。
type ModelSeries struct {
	Label    string  `json:"label"`
	Provider string  `json:"provider"`
	Model    string  `json:"model"`
	Points   []Point `json:"points"` // 按日期从早到晚
}

// Series 是 Timeline 的结果。
type Series struct {
	Bucket   Bucket        `json:"bucket"`
	Timezone string        `json:"timezone"`
	Models   []ModelSeries `json:"models"` // 顺序和 Summarize 一样：按总用量从多到少
}

// Timeline 按模型、按时间格子统计 [from, to) 内的用量。
// 一天从哪个时刻算起取决于时区，所以要传页面所在的时区（IANA 名字，例如 Asia/Tokyo），
// 在数据库里用 created_at AT TIME ZONE 换成当地时间再截到天 / 周 / 月。
func (s *Service) Timeline(ctx context.Context, from, to *time.Time, bucket Bucket, tz string) (Series, error) {
	if from != nil && to != nil && from.After(*to) {
		return Series{}, ErrInvalidRange
	}
	switch bucket {
	case BucketDay, BucketWeek, BucketMonth:
	case BucketHour:
		end := time.Now()
		if to != nil {
			end = *to
		}
		if from == nil || end.Sub(*from) > MaxHourRange {
			return Series{}, ErrHourRangeTooLong
		}
	default:
		return Series{}, ErrInvalidBucket
	}
	if tz == "" {
		tz = "UTC"
	}
	// 时区名先在 Go 里校验，避免把任意字符串交给数据库（值本身仍按参数传，不拼进 SQL）。
	if _, err := time.LoadLocation(tz); err != nil {
		return Series{}, fmt.Errorf("%w %q", ErrInvalidTimezone, tz)
	}

	query := s.db.WithContext(ctx).Model(&Record{})
	if from != nil {
		query = query.Where("created_at >= ?", from.UTC())
	}
	if to != nil {
		query = query.Where("created_at < ?", to.UTC())
	}
	var rows []struct {
		Provider     string
		Model        string
		Day          string
		InputTokens  int64
		OutputTokens int64
		Turns        int64
		Calls        int64
	}
	// bucket 只会是上面四个常量之一，可以直接写进 SQL；时区走参数。
	format := "YYYY-MM-DD"
	if bucket == BucketHour {
		format = "YYYY-MM-DD HH24:00"
	}
	day := fmt.Sprintf("to_char(date_trunc('%s', created_at AT TIME ZONE ?), '%s')", bucket, format)
	err := query.Select(day+" AS day, provider, model, SUM(input_tokens) AS input_tokens, "+
		"SUM(output_tokens) AS output_tokens, COUNT(*) AS turns, SUM(calls) AS calls", tz).
		Group("day, provider, model").Order("day").Scan(&rows).Error
	if err != nil {
		return Series{}, fmt.Errorf("按时间统计 token 用量失败: %w", err)
	}

	byLabel := map[string]*ModelSeries{}
	totals := map[string]int64{}
	var order []string
	for _, r := range rows {
		key := label(r.Provider, r.Model)
		m := byLabel[key]
		if m == nil {
			m = &ModelSeries{Label: key, Provider: r.Provider, Model: r.Model}
			byLabel[key] = m
			order = append(order, key)
		}
		m.Points = append(m.Points, Point{Date: r.Day, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, Turns: r.Turns, Calls: r.Calls})
		totals[key] += r.InputTokens + r.OutputTokens
	}
	sort.SliceStable(order, func(i, j int) bool {
		if totals[order[i]] != totals[order[j]] {
			return totals[order[i]] > totals[order[j]]
		}
		return order[i] < order[j]
	})
	result := Series{Bucket: bucket, Timezone: tz, Models: make([]ModelSeries, 0, len(order))}
	for _, key := range order {
		result.Models = append(result.Models, *byLabel[key])
	}
	return result, nil
}
