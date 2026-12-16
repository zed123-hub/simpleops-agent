package access

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// 接口令牌（知识库平台用；表 access_tokens，见 kbstore/migrations/0001_init.sql）。
//
// 给“不是人”的调用方用：SimpleOps Agent 接自家知识库、别的 Agent 或工具通过 MCP 检索。
//   - 管理员在知识库平台“设定 › 接口令牌”里建，选角色（只读 / 运维）；令牌原文只在建好时显示一次，数据库只存哈希。
//   - 令牌以 sok_ 开头，好认，也让 Authenticate 不用去查会话表。
//   - 可以随时作废；作废后立即不能用。最后使用时间每分钟最多更新一次。

// APITokenPrefix 是接口令牌的前缀。
const APITokenPrefix = "sok_"

// ErrTokenNotFound 表示令牌不存在或已作废。
var ErrTokenNotFound = errors.New("令牌不存在或已经作废")

// APIToken 是一个接口令牌（不含原文）。
type APIToken struct {
	ID         uint       `gorm:"primaryKey" json:"id"`
	Name       string     `json:"name"`
	Role       Role       `json:"role"`
	TokenHash  string     `json:"-"`
	TokenHint  string     `json:"token_hint"` // 原文的后 4 位，列表里认令牌用
	CreatedBy  string     `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
	// Projects 不为空时，这个令牌只能查、写这几个项目（一个知识库平台给几套 Agent 共用时用）。空 = 不限。
	Projects []string `gorm:"serializer:json" json:"projects"`
}

// TableName 指定表名。
func (APIToken) TableName() string { return "access_tokens" }

// CreatedToken 是刚建好的令牌：原文只在这里出现一次。
type CreatedToken struct {
	Token APIToken `json:"token"`
	Raw   string   `json:"raw"`
}

// CreateAPIToken 建一个接口令牌。角色只能是只读或运维：令牌不能管理账号和设定。
// projects 不为空时只允许这几个项目（调用方已核对过项目存在）。
func (s *Service) CreateAPIToken(ctx context.Context, name string, role Role, projects []string, by string) (*CreatedToken, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 60 {
		return nil, fmt.Errorf("%w：令牌名称要填，最多 60 个字", ErrInvalid)
	}
	if role != RoleViewer && role != RoleOperator {
		return nil, fmt.Errorf("%w：令牌的角色只能是只读（viewer）或运维（operator）", ErrInvalid)
	}
	raw, err := newRawToken(APITokenPrefix)
	if err != nil {
		return nil, err
	}
	t := APIToken{Name: name, Role: role, TokenHash: hashToken(raw), TokenHint: raw[len(raw)-4:],
		CreatedBy: by, CreatedAt: s.now(), Projects: cleanProjects(projects)}
	if err := s.db.WithContext(ctx).Create(&t).Error; err != nil {
		return nil, err
	}
	return &CreatedToken{Token: t, Raw: raw}, nil
}

// ListAPITokens 列出所有令牌（含已作废的，最新的在前）。
func (s *Service) ListAPITokens(ctx context.Context) ([]APIToken, error) {
	var list []APIToken
	err := s.db.WithContext(ctx).Order("id DESC").Find(&list).Error
	return list, err
}

// RevokeAPIToken 作废一个令牌。
func (s *Service) RevokeAPIToken(ctx context.Context, id uint) (*APIToken, error) {
	var t APIToken
	err := s.db.WithContext(ctx).Where("id = ? AND revoked_at IS NULL", id).First(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrTokenNotFound
	}
	if err != nil {
		return nil, err
	}
	now := s.now()
	if err := s.db.WithContext(ctx).Model(&t).Update("revoked_at", now).Error; err != nil {
		return nil, err
	}
	t.RevokedAt = &now
	return &t, nil
}

// ErrTokenActive 表示令牌还能用，要先作废才能删记录。
var ErrTokenActive = errors.New("令牌还没作废：先作废，再删记录")

// DeleteAPIToken 删掉一个已作废的令牌记录（列表里不再显示）。还能用的令牌要先作废，避免一步误删正在用的。
func (s *Service) DeleteAPIToken(ctx context.Context, id uint) (*APIToken, error) {
	var t APIToken
	err := s.db.WithContext(ctx).Where("id = ?", id).First(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrTokenNotFound
	}
	if err != nil {
		return nil, err
	}
	if t.RevokedAt == nil {
		return nil, ErrTokenActive
	}
	if err := s.db.WithContext(ctx).Delete(&APIToken{}, t.ID).Error; err != nil {
		return nil, err
	}
	return &t, nil
}

// authenticateAPIToken 用接口令牌找到调用方。
func (s *Service) authenticateAPIToken(ctx context.Context, raw string) (*Principal, error) {
	var t APIToken
	err := s.db.WithContext(ctx).Where("token_hash = ? AND revoked_at IS NULL", hashToken(raw)).First(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	now := s.now()
	if t.LastUsedAt == nil || now.Sub(*t.LastUsedAt) > time.Minute {
		s.db.WithContext(ctx).Model(&APIToken{}).Where("id = ?", t.ID).Update("last_used_at", now)
	}
	return &Principal{Name: "令牌：" + t.Name, Role: t.Role, TokenID: t.ID, Projects: t.Projects}, nil
}

// cleanProjects 去掉空的和重复的项目 ID；一个都没有时是空切片（不限）。
func cleanProjects(list []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, p := range list {
		p = strings.TrimSpace(p)
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// AllowsProject 说明调用方能不能碰这个项目：不是限定了项目的接口令牌都能。
func (p *Principal) AllowsProject(id string) bool {
	if p == nil || len(p.Projects) == 0 {
		return true
	}
	for _, x := range p.Projects {
		if x == id {
			return true
		}
	}
	return false
}
