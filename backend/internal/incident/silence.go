package incident

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 本文件是维护静默：计划内的维护、发布、压测期间，告警照样会来，但不该花 token 调查、也不该通知人。
//
// 一条静默 = 一组条件（全部符合才算命中）+ 一段时间 + 原因。期间命中的告警：
//   - 新告警：照样建故障（留个记录，事后能查），但标“静默”，不调查、不发“新故障”通知、不触发事件任务；
//   - 归并进已有故障的告警、已有告警变严重：照样记下，不通知、不重新调查，故障的级别先不变；
//   - 恢复后又发生：只记次数，不重新调查、不触发事件任务。
//
// 到期自动失效，也可以提前结束。期间新建的故障，静默结束后不会补调查，需要的话在故障页面点“开始调查”；
// 已有故障里变严重的告警还在报的话，静默结束后按“级别升高”通知一次、重新调查一次（markFiredAgain）。
// 条件和 Alertmanager 的 silence 类似，只是更简单：值可以用 * 通配，不区分大小写。

// Matcher 是静默的一个条件。Name 是 alertname（告警名）、severity（级别）、target（对象）或任意标签名。
type Matcher struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Silence 是一条维护静默（表 silences）。
type Silence struct {
	ID             uint       `gorm:"primaryKey" json:"id"`
	ProjectID      string     `json:"project_id"`
	Environment    string     `json:"environment"`
	Matchers       []Matcher  `gorm:"serializer:json" json:"matchers"`
	Reason         string     `json:"reason"`
	StartsAt       time.Time  `json:"starts_at"`
	EndsAt         time.Time  `json:"ends_at"`
	FromIncidentID *uint      `json:"from_incident_id,omitempty"`
	MatchedCount   int        `json:"matched_count"`
	CreatedBy      string     `json:"created_by"`
	CreatedAt      time.Time  `json:"created_at"`
	CancelledAt    *time.Time `json:"cancelled_at,omitempty"`
	CancelledBy    string     `json:"cancelled_by,omitempty"`
	// State 是现在的状态（不存库）：pending 还没开始 / active 生效中 / expired 已到期 / cancelled 已提前结束。
	State string `gorm:"-" json:"state"`
}

// TableName 指定表名（0018_event_tasks.sql）。
func (Silence) TableName() string { return "silences" }

// 静默状态（Silence.State）。
const (
	SilencePending   = "pending"
	SilenceActive    = "active"
	SilenceExpired   = "expired"
	SilenceCancelled = "cancelled"
)

// ErrSilence 表示静默的设置不合法。
var ErrSilence = errors.New("静默设置不合法")

// 静默的范围。
const (
	maxSilenceMatchers = 10
	maxSilenceDuration = 7 * 24 * time.Hour  // 最长 7 天：再长就该改告警规则了
	maxSilenceAhead    = 30 * 24 * time.Hour // 最多提前 30 天安排
)

var labelNamePattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_.-]{0,99}$`)

// stateAt 返回静默在某个时刻的状态。
func (sl *Silence) stateAt(now time.Time) string {
	switch {
	case sl.CancelledAt != nil:
		return SilenceCancelled
	case now.Before(sl.StartsAt):
		return SilencePending
	case !now.Before(sl.EndsAt):
		return SilenceExpired
	}
	return SilenceActive
}

// matches 判断一条告警符不符合静默的全部条件。
func (sl *Silence) matches(alertName, severity, target string, labels map[string]string) bool {
	if len(sl.Matchers) == 0 {
		return false
	}
	for _, m := range sl.Matchers {
		var v string
		switch m.Name {
		case "alertname":
			v = alertName
		case "severity":
			v = severity
		case "target":
			v = target
		default:
			v = labels[m.Name]
		}
		if !globMatch(m.Value, v) {
			return false
		}
	}
	return true
}

// describe 把条件写成一行，例如“alertname=Disk*，target=vm-01”。
func (sl *Silence) describe() string {
	parts := make([]string, 0, len(sl.Matchers))
	for _, m := range sl.Matchers {
		parts = append(parts, m.Name+"="+m.Value)
	}
	return strings.Join(parts, "，")
}

// globMatch：pattern 里的 * 匹配任意字符，不区分大小写。
func globMatch(pattern, s string) bool {
	re := "(?is)^" + strings.ReplaceAll(regexp.QuoteMeta(strings.TrimSpace(pattern)), `\*`, ".*") + "$"
	ok, err := regexp.MatchString(re, strings.TrimSpace(s))
	return err == nil && ok
}

// SilenceInput 是新建静默时页面提交的内容。结束时间给 EndsAt 或 DurationMinutes 其一。
type SilenceInput struct {
	Matchers        []Matcher  `json:"matchers"`
	Reason          string     `json:"reason"`
	StartsAt        *time.Time `json:"starts_at"` // 为空 = 现在开始
	EndsAt          *time.Time `json:"ends_at"`
	DurationMinutes int        `json:"duration_minutes"`
	FromIncidentID  *uint      `json:"from_incident_id"`
}

// CreateSilence 新建维护静默。
func (s *Service) CreateSilence(ctx context.Context, scope inventory.Scope, in SilenceInput, by string) (*Silence, error) {
	if _, err := s.inventory.Environment(scope); err != nil {
		return nil, fmt.Errorf("%w：%v", ErrSilence, err)
	}
	sl := &Silence{ProjectID: scope.ProjectID, Environment: scope.Environment, CreatedBy: by}
	reason := strings.TrimSpace(in.Reason)
	switch {
	case utf8.RuneCountInString(reason) < 2:
		return nil, fmt.Errorf("%w：写一下原因（至少 2 个字），例如“storefront 发布”", ErrSilence)
	case utf8.RuneCountInString(reason) > 500:
		return nil, fmt.Errorf("%w：原因最多 500 字", ErrSilence)
	case len(in.Matchers) == 0:
		return nil, fmt.Errorf("%w：至少要有一个条件（例如告警名、对象）", ErrSilence)
	case len(in.Matchers) > maxSilenceMatchers:
		return nil, fmt.Errorf("%w：最多 %d 个条件", ErrSilence, maxSilenceMatchers)
	}
	sl.Reason = reason
	specific := false
	seen := map[string]bool{}
	for _, m := range in.Matchers {
		name, value := strings.TrimSpace(m.Name), strings.TrimSpace(m.Value)
		switch {
		case !labelNamePattern.MatchString(name):
			return nil, fmt.Errorf("%w：条件名“%s”不对，只能是 alertname、severity、target 或标签名", ErrSilence, name)
		case seen[name]:
			return nil, fmt.Errorf("%w：条件“%s”写了两次", ErrSilence, name)
		case value == "":
			return nil, fmt.Errorf("%w：条件“%s”的值不能为空（任意值就别加这个条件）", ErrSilence, name)
		case utf8.RuneCountInString(value) > 200:
			return nil, fmt.Errorf("%w：条件的值最多 200 个字", ErrSilence)
		}
		seen[name] = true
		if strings.Trim(value, "*") != "" {
			specific = true
		}
		sl.Matchers = append(sl.Matchers, Matcher{Name: name, Value: value})
	}
	if !specific {
		return nil, fmt.Errorf("%w：条件全是 *，会把环境里所有告警都静默掉；至少写一个具体的告警名或对象", ErrSilence)
	}

	now := time.Now()
	sl.StartsAt = now
	if in.StartsAt != nil && in.StartsAt.After(now) {
		if in.StartsAt.Sub(now) > maxSilenceAhead {
			return nil, fmt.Errorf("%w：最多提前 30 天安排", ErrSilence)
		}
		sl.StartsAt = *in.StartsAt
	}
	switch {
	case in.EndsAt != nil:
		sl.EndsAt = *in.EndsAt
	case in.DurationMinutes > 0:
		sl.EndsAt = sl.StartsAt.Add(time.Duration(in.DurationMinutes) * time.Minute)
	default:
		return nil, fmt.Errorf("%w：选一下静默多久", ErrSilence)
	}
	switch {
	case !sl.EndsAt.After(sl.StartsAt) || !sl.EndsAt.After(now):
		return nil, fmt.Errorf("%w：结束时间要在开始时间和现在之后", ErrSilence)
	case sl.EndsAt.Sub(sl.StartsAt) > maxSilenceDuration:
		return nil, fmt.Errorf("%w：一次最长静默 7 天（再长就该改告警规则了）", ErrSilence)
	}
	if in.FromIncidentID != nil && *in.FromIncidentID != 0 {
		inc, err := s.get(ctx, *in.FromIncidentID)
		if err != nil || inc.ProjectID != scope.ProjectID || inc.Environment != scope.Environment {
			return nil, fmt.Errorf("%w：故障 #%d 不在这个环境里", ErrSilence, *in.FromIncidentID)
		}
		sl.FromIncidentID = in.FromIncidentID
	}
	if err := s.db.WithContext(ctx).Create(sl).Error; err != nil {
		return nil, fmt.Errorf("保存静默失败: %w", err)
	}
	sl.State = sl.stateAt(now)
	if sl.FromIncidentID != nil {
		s.addEvent(ctx, *sl.FromIncidentID, EventSilenced, fmt.Sprintf("%s 设了维护静默 #%d（%s，到 %s）：%s",
			operatorName(by), sl.ID, sl.describe(), sl.EndsAt.In(s.location(scope)).Format("01-02 15:04"), sl.Reason))
	}
	return sl, nil
}

// ListSilences 列出环境的静默：生效中和还没开始的在前，然后是最近结束的（最多 100 条）。
func (s *Service) ListSilences(ctx context.Context, scope inventory.Scope) ([]Silence, error) {
	list := []Silence{}
	if err := s.db.WithContext(ctx).Where("project_id = ? AND environment = ?", scope.ProjectID, scope.Environment).
		Order("ends_at DESC, id DESC").Limit(100).Find(&list).Error; err != nil {
		return nil, err
	}
	now := time.Now()
	current, ended := []Silence{}, []Silence{}
	for i := range list {
		list[i].State = list[i].stateAt(now)
		if list[i].State == SilenceActive || list[i].State == SilencePending {
			current = append(current, list[i])
		} else {
			ended = append(ended, list[i])
		}
	}
	return append(current, ended...), nil
}

// CancelSilence 提前结束静默。
func (s *Service) CancelSilence(ctx context.Context, id uint, by string) (*Silence, error) {
	var sl Silence
	if err := s.db.WithContext(ctx).First(&sl, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w：静默 #%d 不存在", ErrNotFound, id)
		}
		return nil, err
	}
	now := time.Now()
	switch sl.stateAt(now) {
	case SilenceCancelled, SilenceExpired:
		return nil, fmt.Errorf("%w：静默 #%d 已经结束了", ErrSilence, id)
	}
	if err := s.db.WithContext(ctx).Model(&sl).Updates(map[string]any{"cancelled_at": now, "cancelled_by": by}).Error; err != nil {
		return nil, err
	}
	sl.CancelledAt, sl.CancelledBy = &now, by
	sl.State = SilenceCancelled
	return &sl, nil
}

// activeSilences 返回环境现在生效的静默（处理一批告警前读一次）。
func (s *Service) activeSilences(ctx context.Context, scope inventory.Scope) []Silence {
	var list []Silence
	now := time.Now()
	s.db.WithContext(ctx).Where("project_id = ? AND environment = ? AND cancelled_at IS NULL AND starts_at <= ? AND ends_at > ?",
		scope.ProjectID, scope.Environment, now, now).Order("id").Find(&list)
	return list
}

// silenceFor 在生效的静默里找第一条命中这条告警的，并给它的命中次数加 1。没有命中返回 nil。
func (s *Service) silenceFor(ctx context.Context, list []Silence, alertName, severity, target string, labels map[string]string) *Silence {
	for i := range list {
		if list[i].matches(alertName, severity, target, labels) {
			s.db.WithContext(ctx).Model(&Silence{}).Where("id = ?", list[i].ID).Update("matched_count", gorm.Expr("matched_count + 1"))
			return &list[i]
		}
	}
	return nil
}

// silenceNote 是时间线上“静默期间收到”的说明。
func (s *Service) silenceNote(sl *Silence, scope inventory.Scope) string {
	return fmt.Sprintf("维护静默 #%d 期间（%s，到 %s）：只记录，不调查、不通知、不触发任务",
		sl.ID, sl.Reason, sl.EndsAt.In(s.location(scope)).Format("01-02 15:04"))
}
