// Package access 管账号登录、角色和操作日志（设计见 docs/design/12 4.2 节）。
//
// 每个人用自己的账号登录网页。角色分三类：
//   - 只读（viewer）：提问、看会话、看故障、看知识库；
//   - 运维（operator）：只读的全部 + 知识库增删改、审核故障复盘、解决故障、管理技能；
//   - 管理员（admin）：全部配置，包括模型、向量模型、数据库信息、工具开关、资源管理和操作日志。
//
// 根账号（SimpleOps）是唯一能管理用户的账号：新建账号、改角色、重置密码、停用。程序启动时没有根账号就自动建，
// 初始密码也是 SimpleOps，第一次登录必须先改密码（见 users.go）。
//
// 安装时生成的令牌（simpleops.env 里那个）仍然有效，角色是管理员，只给服务器上的脚本调用接口用（导入示例知识、部署检查），
// 不能管理用户。没有配置安装令牌时是本机开发模式：不用登录，所有请求都当根账号。
package access

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
)

// Role 是角色。
type Role string

const (
	RoleViewer   Role = "viewer"
	RoleOperator Role = "operator"
	RoleAdmin    Role = "admin"
)

// roleLevel 用于比较角色高低。
var roleLevel = map[Role]int{RoleViewer: 1, RoleOperator: 2, RoleAdmin: 3}

// Valid 判断是不是认识的角色。
func (r Role) Valid() bool { return roleLevel[r] > 0 }

// Allows 判断这个角色能不能做要求 need 角色的事（高角色包含低角色的权限）。
func (r Role) Allows(need Role) bool { return roleLevel[r] >= roleLevel[need] }

// Label 返回角色的中文名。
func (r Role) Label() string {
	switch r {
	case RoleViewer:
		return "只读"
	case RoleOperator:
		return "运维"
	case RoleAdmin:
		return "管理员"
	}
	return string(r)
}

// 错误。
var (
	ErrUnauthorized = errors.New("没有登录或登录已过期，请重新登录")
	ErrNotFound     = errors.New("用户不存在")
	ErrInvalid      = errors.New("参数不对")
)

// Principal 是“谁在调用接口”。
type Principal struct {
	UserID      uint   `json:"user_id,omitempty"`
	Name        string `json:"name"` // 用户名；安装令牌、开发模式时是说明文字
	DisplayName string `json:"display_name,omitempty"`
	Role        Role   `json:"role"`
	// Root 表示根账号，唯一能管理用户的账号（开发模式下也当根账号）。
	Root bool `json:"root"`
	// MustChangePassword 表示还在用初始密码或被重置的密码，改密码之前其它接口都不能用。
	MustChangePassword bool `json:"must_change_password"`
	// SessionID 是这次登录的会话，退出登录、改密码时用。
	SessionID uint `json:"-"`
	// Install 表示用的是安装时生成的令牌（服务器上的脚本）。
	Install bool `json:"install"`
	// Dev 表示没有配置安装令牌（只适合本机开发），不用登录，所有人都当根账号。
	Dev bool `json:"dev"`
	// TokenID 不为 0 表示用的是接口令牌（知识库平台“设定 › 接口令牌”里建的，见 apitokens.go）。
	TokenID uint `json:"token_id,omitempty"`
	// Projects 是接口令牌限定的项目（空 = 不限），见 AllowsProject。
	Projects []string `json:"projects,omitempty"`
}

// Actor 返回操作日志里的“操作人”：用户名。脚本用安装令牌、程序用接口令牌调用时，可以用请求头 X-Operator 补一个说明
// （SimpleOps Agent 代用户发布复盘、开发资料时写的是 Agent 那边的用户名）。
func (p Principal) Actor(operator string) string {
	operator = strings.TrimSpace(operator)
	if utf8.RuneCountInString(operator) > 40 {
		operator = string([]rune(operator)[:40])
	}
	if (p.Install || p.Dev || p.TokenID != 0) && operator != "" {
		return fmt.Sprintf("%s（%s）", p.Name, operator)
	}
	return p.Name
}

// Service 是账号、登录和操作日志服务。
type Service struct {
	db           *gorm.DB
	installToken string
	now          func() time.Time
	limiter      *loginLimiter
}

// NewService 创建服务。installToken 为空表示本机开发模式（不用登录）。
func NewService(db *gorm.DB, installToken string) *Service {
	now := func() time.Time { return time.Now().UTC() }
	return &Service{db: db, installToken: installToken, now: now, limiter: newLoginLimiter(now)}
}

// Authenticate 校验请求带的令牌（浏览器登录后拿到的会话令牌，或脚本用的安装令牌），返回调用者。
func (s *Service) Authenticate(ctx context.Context, raw string) (*Principal, error) {
	if s.installToken == "" {
		return &Principal{Name: "本机开发", Role: RoleAdmin, Root: true, Dev: true}, nil
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, ErrUnauthorized
	}
	// 用固定时间比较，防止通过响应时间猜令牌。
	if subtle.ConstantTimeCompare([]byte(raw), []byte(s.installToken)) == 1 {
		return &Principal{Name: "安装令牌", Role: RoleAdmin, Install: true}, nil
	}
	if strings.HasPrefix(raw, APITokenPrefix) {
		return s.authenticateAPIToken(ctx, raw)
	}
	return s.authenticateSession(ctx, raw)
}

// newRawToken 生成一个随机令牌：前缀 + 32 字节随机数（base64url）。
func newRawToken(prefix string) (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

// hashToken 返回令牌的 SHA-256。令牌本身是 256 位随机数，不需要加盐和慢哈希。
func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
