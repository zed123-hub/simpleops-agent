// Package runsettings 是管理员在页面上调的全局运行设置（“设定 › 并发与重试”）：
//
//   - 同时回答上限：整台服务同时进行的回答最多几个（网页提问、故障自动调查、记忆摘要共用），多出来的排队；
//   - 模型限流时自动重试几次：模型返回 429、502/503/504/529 时等 3、8、20 秒再试，最多 3 次，0 表示不重试；
//   - 多 Agent：允许主管派子 Agent、同时最多几个子 Agent（默认 6、最多 6）、查得多时写答复前先交复核员查结论要点。
//     三项都按“零值 = 默认”存（team_off、review_off、max_sub_agents 为 0 表示默认 6），以前存的设置不用迁移。
//
// 保存后立即生效，不用重启。存在 app_settings 表 name='runtime' 的一行里；没有这一行时，
// 同时回答上限用 config.yaml 的 agent.max_concurrent_turns，重试用默认 3 次。
package runsettings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 取值范围。同时回答上限不提供“不限”：小机器和模型额度都扛不住无限并发。
const (
	MinConcurrentTurns = 1
	MaxConcurrentTurns = 20
	MaxModelRetries    = 3 // 等待时间 3、8、20 秒，只有三档
	DefaultRetries     = 3
	MaxSubAgents       = 6 // 同时最多几个子 Agent 能设的最大值（agent.MaxMaxRunning）

	rowName = "runtime"
)

// ErrInvalid 表示提交的值超出范围。
var ErrInvalid = errors.New("设置不合法")

// Values 是可以在页面上改的值。
type Values struct {
	MaxConcurrentTurns int `json:"max_concurrent_turns"`
	ModelRetries       int `json:"model_retries"`
	// TeamOff 为 true 表示不允许主管派子 Agent（回到单 Agent）；默认允许。
	TeamOff bool `json:"team_off"`
	// MaxSubAgents 是同时最多几个子 Agent（1～6），0 表示默认 6。
	MaxSubAgents int `json:"max_sub_agents"`
	// ReviewOff 为 true 表示查得多时写答复前不交复核员查结论要点；默认交。
	ReviewOff bool `json:"review_off"`
}

// Validate 检查取值范围。
func (v Values) Validate() error {
	if v.MaxConcurrentTurns < MinConcurrentTurns || v.MaxConcurrentTurns > MaxConcurrentTurns {
		return fmt.Errorf("%w：同时回答上限要在 %d～%d 之间", ErrInvalid, MinConcurrentTurns, MaxConcurrentTurns)
	}
	if v.ModelRetries < 0 || v.ModelRetries > MaxModelRetries {
		return fmt.Errorf("%w：自动重试次数要在 0～%d 之间", ErrInvalid, MaxModelRetries)
	}
	if v.MaxSubAgents < 0 || v.MaxSubAgents > MaxSubAgents {
		return fmt.Errorf("%w：同时最多几个子 Agent 要在 1～%d 之间", ErrInvalid, MaxSubAgents)
	}
	return nil
}

// Appliers 是保存后要通知的地方（为 nil 的跳过）。
type Appliers struct {
	SetMaxConcurrentTurns func(n int)
	SetModelRetries       func(n int)
	// SetTeam 把多 Agent 的设置交给对话服务：允许派子 Agent、同时最多几个（0 表示默认）、要不要复核。
	SetTeam func(enabled bool, maxSubAgents int, review bool)
	// QueueStats 返回现在正在回答和排队的数量，页面上显示用。
	QueueStats func() (running, waiting int)
}

// View 是 GET 返回给页面的内容。
type View struct {
	Values
	Defaults  Values     `json:"defaults"` // 没在页面上改过时用的值（配置文件 + 程序默认）
	Custom    bool       `json:"custom"`   // 页面上改过
	Running   int        `json:"running"`  // 正在回答
	Waiting   int        `json:"waiting"`  // 排队中
	UpdatedBy string     `json:"updated_by,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// row 是 app_settings 表的一行。
type row struct {
	Name      string `gorm:"primaryKey"`
	Value     []byte `gorm:"type:jsonb"`
	UpdatedBy string
	UpdatedAt time.Time
}

func (row) TableName() string { return "app_settings" }

// Service 读写运行设置，并把值交给 chat、llm。
type Service struct {
	db       *gorm.DB
	defaults Values
	apply    Appliers

	mu        sync.RWMutex
	current   Values
	custom    bool
	updatedBy string
	updatedAt *time.Time
}

// New 读出已保存的设置（没有就用默认值）并立即生效。configConcurrent 是 config.yaml 的 agent.max_concurrent_turns。
func New(ctx context.Context, db *gorm.DB, configConcurrent int, apply Appliers) (*Service, error) {
	defaults := Values{MaxConcurrentTurns: configConcurrent, ModelRetries: DefaultRetries}
	if defaults.MaxConcurrentTurns < MinConcurrentTurns {
		defaults.MaxConcurrentTurns = 3 // 旧配置写 0（不限）时，页面上从 3 开始
	}
	s := &Service{db: db, defaults: defaults, apply: apply, current: defaults}
	if configConcurrent <= 0 {
		s.current.MaxConcurrentTurns = configConcurrent // 配置文件写了不限，没在页面改过之前照旧
	}
	var rows []row
	if err := db.WithContext(ctx).Where("name = ?", rowName).Limit(1).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("读取运行设置失败: %w", err)
	}
	if len(rows) == 1 {
		var saved Values
		if err := json.Unmarshal(rows[0].Value, &saved); err == nil && saved.Validate() == nil {
			at := rows[0].UpdatedAt
			s.current, s.custom, s.updatedBy, s.updatedAt = saved, true, rows[0].UpdatedBy, &at
		}
	}
	s.push()
	return s, nil
}

// Current 返回现在生效的值。
func (s *Service) Current() Values {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.current
}

// View 返回给页面看的内容。
func (s *Service) View() View {
	s.mu.RLock()
	v := View{Values: s.current, Defaults: s.defaults, Custom: s.custom, UpdatedBy: s.updatedBy, UpdatedAt: s.updatedAt}
	s.mu.RUnlock()
	if s.apply.QueueStats != nil {
		v.Running, v.Waiting = s.apply.QueueStats()
	}
	return v
}

// Save 保存并立即生效。
func (s *Service) Save(ctx context.Context, v Values, by string) (View, error) {
	if err := v.Validate(); err != nil {
		return View{}, err
	}
	body, _ := json.Marshal(v)
	now := time.Now()
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "name"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_by", "updated_at"}),
	}).Create(&row{Name: rowName, Value: body, UpdatedBy: by, UpdatedAt: now}).Error
	if err != nil {
		return View{}, fmt.Errorf("保存运行设置失败: %w", err)
	}
	s.mu.Lock()
	s.current, s.custom, s.updatedBy, s.updatedAt = v, true, by, &now
	s.mu.Unlock()
	s.push()
	return s.View(), nil
}

// push 把现在的值交给 chat（排队名额）和 llm（重试次数）。
func (s *Service) push() {
	v := s.Current()
	if s.apply.SetMaxConcurrentTurns != nil {
		s.apply.SetMaxConcurrentTurns(v.MaxConcurrentTurns)
	}
	if s.apply.SetModelRetries != nil {
		s.apply.SetModelRetries(v.ModelRetries)
	}
	if s.apply.SetTeam != nil {
		s.apply.SetTeam(!v.TeamOff, v.MaxSubAgents, !v.ReviewOff)
	}
}
