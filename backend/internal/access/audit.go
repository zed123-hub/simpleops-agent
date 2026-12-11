package access

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// 操作日志：记录所有修改类操作——谁、什么时候、做了什么、对象 ID、来源 IP。
// 只增不改（数据库触发器拦住了 UPDATE 和 DELETE）。日志里不记 key、密码这类内容。

// Entry 是一条操作日志。
type Entry struct {
	ID         uint            `gorm:"primaryKey" json:"id"`
	At         time.Time       `json:"at"`
	Actor      string          `json:"actor"`
	Role       Role            `json:"role"`
	Action     string          `json:"action"` // 例如 knowledge.document.delete
	TargetType string          `json:"target_type"`
	TargetID   string          `json:"target_id"`
	Summary    string          `json:"summary"` // 一句话：删除文档《磁盘满处理》
	Detail     json.RawMessage `gorm:"type:jsonb" json:"detail"`
	IP         string          `json:"ip"`
}

// TableName 指定表名。
func (Entry) TableName() string { return "audit_logs" }

// Record 写一条操作日志。detail 会序列化成 JSON，调用方保证里面没有 key、密码。
func (s *Service) Record(ctx context.Context, e Entry, detail any) error {
	if e.At.IsZero() {
		e.At = s.now()
	}
	e.Detail = json.RawMessage(`{}`)
	if detail != nil {
		if b, err := json.Marshal(detail); err == nil {
			e.Detail = b
		}
	}
	return s.db.WithContext(ctx).Create(&e).Error
}

// LogFilter 是查操作日志的条件。
type LogFilter struct {
	Actor    string    // 按操作人模糊匹配
	Action   string    // 按动作前缀匹配，例如 knowledge.
	From, To time.Time // 时间段，零值表示不限
	BeforeID uint      // 翻页：只看比这个 ID 更早的
	Limit    int       // 默认 50，最多 200
}

// ListLogs 按时间倒序查操作日志。
func (s *Service) ListLogs(ctx context.Context, f LogFilter) ([]Entry, error) {
	q := s.db.WithContext(ctx).Model(&Entry{})
	if a := strings.TrimSpace(f.Actor); a != "" {
		q = q.Where("actor ILIKE ?", "%"+escapeLike(a)+"%")
	}
	if a := strings.TrimSpace(f.Action); a != "" {
		q = q.Where("action LIKE ?", escapeLike(a)+"%")
	}
	if !f.From.IsZero() {
		q = q.Where("at >= ?", f.From)
	}
	if !f.To.IsZero() {
		q = q.Where("at < ?", f.To)
	}
	if f.BeforeID > 0 {
		q = q.Where("id < ?", f.BeforeID)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	var entries []Entry
	err := q.Order("id DESC").Limit(min(limit, 200)).Find(&entries).Error
	return entries, err
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
