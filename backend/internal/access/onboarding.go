package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// 首次使用引导的进度（docs/design/16“首次使用引导”）。
//
// 装好后第一次打开网页，管理员走一遍：欢迎 → 1 接模型 → 2 登记这台机器 → 3 第一个问题 → 完成页。
// 进度按账号存在 users.onboarding（JSON），换浏览器、中途退出再回来都能接着走。
// 每一步“做完没有”看真实数据（有没有能用的模型、有没有登记服务器……），这里只记“走到哪、跳过了哪几步”。

// 引导的步骤。
const (
	OnboardingWelcome  = "welcome"
	OnboardingModel    = "model"
	OnboardingHost     = "host"
	OnboardingQuestion = "question"
	OnboardingDone     = "done"
)

// onboardingSteps 是全部步骤；skippableSteps 是可以跳过的三步。
var (
	onboardingSteps = []string{OnboardingWelcome, OnboardingModel, OnboardingHost, OnboardingQuestion, OnboardingDone}
	skippableSteps  = []string{OnboardingModel, OnboardingHost, OnboardingQuestion}
)

// Onboarding 是一个账号的引导进度。
type Onboarding struct {
	Step        string     `json:"step,omitempty"`
	Skipped     []string   `json:"skipped,omitempty"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	DismissedAt *time.Time `json:"dismissed_at,omitempty"` // “以后再说”或中途退出：不再自动弹
	DoneAt      *time.Time `json:"done_at,omitempty"`
	// HintSourcesSeen：第 3 步“点来源可以看原始数据”的提示只出现一次。
	HintSourcesSeen bool `json:"hint_sources_seen,omitempty"`
	// FirstVisitSeen：普通账号（不是管理员）第一次登录时的小卡片看过了。
	FirstVisitSeen bool `json:"first_visit_seen,omitempty"`
	// Upgraded：升级前就有的账号，系统早就在用了，不自动弹引导（迁移 0024 写入）。
	Upgraded bool `json:"upgraded,omitempty"`
}

// OnboardingUpdate 是页面提交的变化，没填的字段不改。
type OnboardingUpdate struct {
	Step            *string  `json:"step"`
	Skipped         []string `json:"skipped"` // 非 nil 时整体替换
	Dismissed       *bool    `json:"dismissed"`
	HintSourcesSeen *bool    `json:"hint_sources_seen"`
	FirstVisitSeen  *bool    `json:"first_visit_seen"`
	// Restart 为 true 表示从上手检查页或头像菜单重新打开引导：清掉“以后再说”和跳过的步骤，从欢迎页开始。
	// 走完的时间（done_at）保留：它是“开始使用”的日子，再走一遍也不变。
	Restart bool `json:"restart"`
}

// ErrNoAccount 表示当前身份不是一个账号（安装令牌、开发模式），没有地方存引导进度。
var ErrNoAccount = errors.New("这个身份不是登录账号，不保存引导进度")

// Onboarding 读一个账号的引导进度。
func (s *Service) Onboarding(ctx context.Context, userID uint) (Onboarding, error) {
	var state Onboarding
	if userID == 0 {
		return state, ErrNoAccount
	}
	var raw []byte
	row := s.db.WithContext(ctx).Raw(`SELECT onboarding FROM users WHERE id = ?`, userID).Row()
	if err := row.Scan(&raw); err != nil {
		return state, fmt.Errorf("读取引导进度失败：%w", err)
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &state); err != nil {
			return Onboarding{}, nil // 内容坏了就当没走过，不影响使用
		}
	}
	return state, nil
}

// UpdateOnboarding 按页面提交的变化更新进度，返回更新后的进度和这次是不是“刚走完”（调用方据此写操作日志）。
func (s *Service) UpdateOnboarding(ctx context.Context, userID uint, in OnboardingUpdate) (Onboarding, bool, error) {
	state, err := s.Onboarding(ctx, userID)
	if err != nil {
		return state, false, err
	}
	now := s.now()
	finished := false

	if in.Restart {
		state.Step, state.Skipped, state.DismissedAt = OnboardingWelcome, nil, nil
	}
	if in.Step != nil {
		step := *in.Step
		if !slices.Contains(onboardingSteps, step) {
			return state, false, fmt.Errorf("不认识的步骤 %q", step)
		}
		if step != OnboardingWelcome && state.StartedAt == nil {
			state.StartedAt = &now
		}
		if step == OnboardingDone && state.DoneAt == nil {
			state.DoneAt, finished = &now, true
		}
		state.Step = step
	}
	if in.Skipped != nil {
		skipped := []string{}
		for _, step := range in.Skipped {
			if !slices.Contains(skippableSteps, step) {
				return state, false, fmt.Errorf("步骤 %q 不能跳过", step)
			}
			if !slices.Contains(skipped, step) {
				skipped = append(skipped, step)
			}
		}
		state.Skipped = skipped
	}
	if in.Dismissed != nil {
		if *in.Dismissed {
			state.DismissedAt = &now
		} else {
			state.DismissedAt = nil
		}
	}
	if in.HintSourcesSeen != nil {
		state.HintSourcesSeen = *in.HintSourcesSeen
	}
	if in.FirstVisitSeen != nil {
		state.FirstVisitSeen = *in.FirstVisitSeen
	}

	raw, err := json.Marshal(state)
	if err != nil {
		return state, false, err
	}
	if err := s.db.WithContext(ctx).Exec(`UPDATE users SET onboarding = ?::jsonb WHERE id = ?`, string(raw), userID).Error; err != nil {
		return state, false, fmt.Errorf("保存引导进度失败：%w", err)
	}
	return state, finished, nil
}

// FirstOnboardingDone 返回这套系统第一次有人走完引导的时间（上手检查页显示“YYYY-MM-DD 开始使用 SimpleOps Agent”），没有返回 nil。
func (s *Service) FirstOnboardingDone(ctx context.Context) (*time.Time, error) {
	var at *time.Time
	row := s.db.WithContext(ctx).Raw(
		`SELECT min((onboarding->>'done_at')::timestamptz) FROM users WHERE onboarding->>'done_at' IS NOT NULL`).Row()
	if err := row.Scan(&at); err != nil {
		return nil, err
	}
	return at, nil
}

// RootUsesDefaultPassword 表示根账号的密码还是安装时的 SimpleOps（欢迎页提醒一句，不强制改）。
func (s *Service) RootUsesDefaultPassword(ctx context.Context) (bool, error) {
	var root User
	if err := s.db.WithContext(ctx).Where("is_root").First(&root).Error; err != nil {
		return false, err
	}
	return bcrypt.CompareHashAndPassword([]byte(root.PasswordHash), []byte(DefaultRootPassword)) == nil, nil
}
