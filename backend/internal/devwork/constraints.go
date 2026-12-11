package devwork

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 本文件是“组织约束”（参考 GitHub Spec Kit 的 constitution）：网段规划、命名规范、安全基线这类
// 每张开发单都要遵守的全局要求，写一次，所有阶段起草时都带给 Agent，检查参数时也按它判断。
//
// 一个项目有一份“项目通用约束”（environment 为空，只有管理员能改），每个环境还可以有一份“本环境约束”。
// 起草和检查时两份合在一起用：说明文字都带上，规则取并集。
//
// 约束分两部分：
//   - 说明（Markdown）：原样交给 Agent，例如命名规范、必须用的组件版本、安全基线；
//   - 规则（Rules）：程序能直接检查的几样——允许使用的网段、保留网段（不能占用）、
//     禁止对全网开放的端口、参数表必须有的参数。改了约束以后，打开阶段时检查结果马上按新规则重算（见 checks.go）。

// Rules 是程序检查用的约束规则。
type Rules struct {
	// 新划分的网段（VPC、子网、Pod / Service 网段……）都必须落在这些网段里；空表示不限
	AllowedCIDRs []string `json:"allowed_cidrs"`
	// 已经被占用、不能再用的网段（办公网、别的环境、对端机房……），新网段不能和它们重叠
	ReservedCIDRs []string `json:"reserved_cidrs"`
	// 安全组、防火墙规则不许对 0.0.0.0/0 开放的端口（比内置的敏感端口提醒更严：是错误）
	ForbiddenPublicPorts []int `json:"forbidden_public_ports"`
	// 参数表里必须有的参数名（没有依据时也要列出来写“待确认”），例如 NTP 服务器、DNS、备份保留天数
	RequiredParams []string `json:"required_params"`
}

// Constraint 是一份组织约束（表 dev_constraints）。
type Constraint struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	ProjectID   string    `json:"project_id"`
	Environment string    `json:"environment"` // 空：项目通用
	Content     string    `json:"content"`
	Rules       Rules     `gorm:"serializer:json" json:"rules"`
	UpdatedBy   string    `json:"updated_by"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (Constraint) TableName() string { return "dev_constraints" }

// ConstraintInput 是保存约束时填写的内容。
type ConstraintInput struct {
	Content string `json:"content"`
	Rules   Rules  `json:"rules"`
}

// Constraints 是一个环境能看到的两份约束（没写过的是空的一份，ID 为 0）。
type Constraints struct {
	Project     Constraint `json:"project"`
	Environment Constraint `json:"environment"`
}

// NetRules 是网络检查（netcheck.go）用到的约束规则，网段已经解析好。
type NetRules struct {
	Allowed        []netip.Prefix
	Reserved       []netip.Prefix
	ForbiddenPorts map[int]bool
}

// effective 是合在一起的约束：交给 Agent 的说明，和检查用的规则。
type effective struct {
	Text     string // 交给 Agent 的说明（两份合在一起，规则也写成文字）；没有约束时为空
	Net      NetRules
	Required []string
}

const (
	maxConstraintRunes = 20000
	maxRuleItems       = 200
)

// GetConstraints 读一个环境的项目通用约束和本环境约束。
func (s *Service) GetConstraints(ctx context.Context, scope inventory.Scope) (*Constraints, error) {
	project, err := s.loadConstraint(ctx, s.db, scope.ProjectID, "")
	if err != nil {
		return nil, err
	}
	env, err := s.loadConstraint(ctx, s.db, scope.ProjectID, scope.Environment)
	if err != nil {
		return nil, err
	}
	return &Constraints{Project: *project, Environment: *env}, nil
}

// SaveConstraints 保存一份约束：environment 为空是项目通用约束（调用方要先检查角色）。
func (s *Service) SaveConstraints(ctx context.Context, projectID, environment string, in ConstraintInput, by string) (*Constraint, error) {
	projectID, environment = strings.TrimSpace(projectID), strings.TrimSpace(environment)
	if environment == "" {
		if _, err := s.inventory.Project(projectID); err != nil {
			return nil, fmt.Errorf("%w：%v", ErrInvalid, err)
		}
	} else if _, err := s.inventory.Environment(inventory.Scope{ProjectID: projectID, Environment: environment}); err != nil {
		return nil, fmt.Errorf("%w：%v", ErrInvalid, err)
	}
	content := strings.TrimSpace(in.Content)
	if utf8.RuneCountInString(content) > maxConstraintRunes {
		return nil, fmt.Errorf("%w：约束说明最多 %d 个字", ErrInvalid, maxConstraintRunes)
	}
	rules, err := cleanRules(in.Rules)
	if err != nil {
		return nil, err
	}
	c, err := s.loadConstraint(ctx, s.db, projectID, environment)
	if err != nil {
		return nil, err
	}
	c.Content, c.Rules, c.UpdatedBy, c.UpdatedAt = content, rules, by, s.now()
	if c.ID == 0 {
		c.CreatedAt = c.UpdatedAt
		err = s.db.WithContext(ctx).Create(c).Error
	} else {
		err = s.db.WithContext(ctx).Save(c).Error
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

// loadConstraint 读一份约束；还没写过时返回空的一份（ID 为 0）。
func (s *Service) loadConstraint(ctx context.Context, db *gorm.DB, projectID, environment string) (*Constraint, error) {
	var c Constraint
	err := db.WithContext(ctx).Where("project_id = ? AND environment = ?", projectID, environment).First(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return &Constraint{ProjectID: projectID, Environment: environment, Rules: emptyRules()}, nil
	}
	if err != nil {
		return nil, err
	}
	c.Rules = fillRules(c.Rules)
	return &c, nil
}

// effectiveConstraints 把项目通用约束和本环境约束合在一起。
func (s *Service) effectiveConstraints(ctx context.Context, db *gorm.DB, projectID, environment string) (*effective, error) {
	project, err := s.loadConstraint(ctx, db, projectID, "")
	if err != nil {
		return nil, err
	}
	env, err := s.loadConstraint(ctx, db, projectID, environment)
	if err != nil {
		return nil, err
	}
	return mergeConstraints(project, env), nil
}

// mergeConstraints 合并两份约束：说明都带上，规则取并集。
func mergeConstraints(list ...*Constraint) *effective {
	eff := &effective{Net: NetRules{ForbiddenPorts: map[int]bool{}}}
	var (
		allowed, reserved, required []string
		ports                       []int
		texts                       []string
	)
	for _, c := range list {
		if c == nil {
			continue
		}
		label := "项目通用约束"
		if c.Environment != "" {
			label = "本环境（" + c.Environment + "）的约束"
		}
		if c.Content != "" {
			texts = append(texts, "### "+label+"\n\n"+c.Content)
		}
		allowed = appendNew(allowed, c.Rules.AllowedCIDRs...)
		reserved = appendNew(reserved, c.Rules.ReservedCIDRs...)
		required = appendNew(required, c.Rules.RequiredParams...)
		for _, p := range c.Rules.ForbiddenPublicPorts {
			if !eff.Net.ForbiddenPorts[p] {
				eff.Net.ForbiddenPorts[p] = true
				ports = append(ports, p)
			}
		}
	}
	for _, raw := range allowed {
		if p, err := netip.ParsePrefix(raw); err == nil {
			eff.Net.Allowed = append(eff.Net.Allowed, p.Masked())
		}
	}
	for _, raw := range reserved {
		if p, err := netip.ParsePrefix(raw); err == nil {
			eff.Net.Reserved = append(eff.Net.Reserved, p.Masked())
		}
	}
	eff.Required = required

	var rules []string
	if len(allowed) > 0 {
		rules = append(rules, "- 新划分的网段（VPC、子网、Pod / Service 网段等）只能在这些网段里："+strings.Join(allowed, "、"))
	}
	if len(reserved) > 0 {
		rules = append(rules, "- 这些网段已经被占用，新网段不能和它们重叠："+strings.Join(reserved, "、"))
	}
	if len(ports) > 0 {
		sort.Ints(ports)
		names := make([]string, len(ports))
		for i, p := range ports {
			names[i] = strconv.Itoa(p)
		}
		rules = append(rules, "- 安全组、防火墙不许对 0.0.0.0/0 开放这些端口："+strings.Join(names, "、"))
	}
	if len(required) > 0 {
		rules = append(rules, "- 参数表必须包含这些参数（没有依据也要列出来写“待确认”）："+strings.Join(required, "、"))
	}
	if len(rules) > 0 {
		texts = append(texts, "### 程序会检查的规则\n\n"+strings.Join(rules, "\n"))
	}
	eff.Text = strings.Join(texts, "\n\n")
	return eff
}

// cleanRules 整理并检查规则：网段统一写成网络地址、去重，端口在 1～65535，每类最多 200 条。
func cleanRules(r Rules) (Rules, error) {
	out := emptyRules()
	for _, group := range []struct {
		name string
		in   []string
		out  *[]string
	}{{"允许的网段", r.AllowedCIDRs, &out.AllowedCIDRs}, {"保留网段", r.ReservedCIDRs, &out.ReservedCIDRs}} {
		for _, raw := range group.in {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}
			p, err := netip.ParsePrefix(raw)
			if err != nil {
				return out, fmt.Errorf("%w：%s里的 %q 不是网段（例如 10.0.0.0/16）", ErrInvalid, group.name, raw)
			}
			*group.out = appendNew(*group.out, p.Masked().String())
		}
		if len(*group.out) > maxRuleItems {
			return out, fmt.Errorf("%w：%s最多 %d 条", ErrInvalid, group.name, maxRuleItems)
		}
	}
	for _, p := range r.ForbiddenPublicPorts {
		if p < 1 || p > 65535 {
			return out, fmt.Errorf("%w：端口 %d 不在 1～65535 之间", ErrInvalid, p)
		}
		if !containsInt(out.ForbiddenPublicPorts, p) {
			out.ForbiddenPublicPorts = append(out.ForbiddenPublicPorts, p)
		}
	}
	sort.Ints(out.ForbiddenPublicPorts)
	for _, name := range r.RequiredParams {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if utf8.RuneCountInString(name) > 100 {
			return out, fmt.Errorf("%w：必填参数名最多 100 个字", ErrInvalid)
		}
		out.RequiredParams = appendNew(out.RequiredParams, name)
	}
	if len(out.ForbiddenPublicPorts) > maxRuleItems || len(out.RequiredParams) > maxRuleItems {
		return out, fmt.Errorf("%w：每类规则最多 %d 条", ErrInvalid, maxRuleItems)
	}
	return out, nil
}

// emptyRules 返回各项都是空列表（不是 null）的规则，前端好处理。
func emptyRules() Rules {
	return Rules{AllowedCIDRs: []string{}, ReservedCIDRs: []string{}, ForbiddenPublicPorts: []int{}, RequiredParams: []string{}}
}

func fillRules(r Rules) Rules {
	e := emptyRules()
	if r.AllowedCIDRs != nil {
		e.AllowedCIDRs = r.AllowedCIDRs
	}
	if r.ReservedCIDRs != nil {
		e.ReservedCIDRs = r.ReservedCIDRs
	}
	if r.ForbiddenPublicPorts != nil {
		e.ForbiddenPublicPorts = r.ForbiddenPublicPorts
	}
	if r.RequiredParams != nil {
		e.RequiredParams = r.RequiredParams
	}
	return e
}

// appendNew 把列表里还没有的加进去（保持顺序）。
func appendNew(list []string, items ...string) []string {
	for _, it := range items {
		if !containsString(list, it) {
			list = append(list, it)
		}
	}
	return list
}

func containsInt(list []int, n int) bool {
	for _, x := range list {
		if x == n {
			return true
		}
	}
	return false
}
