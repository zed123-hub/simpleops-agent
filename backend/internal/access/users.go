package access

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

// 账号和登录会话（表结构见 storage/migrations/0006_users.sql）。
//
//   - 根账号：用户名 SimpleOps，程序启动时没有就自动建，密码也是 SimpleOps（固定的初始设定，不强制改；
//     想改时在头像菜单 › 修改密码里改）。改过又忘了，在服务器上执行 deploy/reset-root-password.sh 恢复成 SimpleOps。
//     根账号不能改角色、不能停用。
//   - 根账号新建的账号也带“必须改密码”：初始密码只有根账号知道，本人第一次登录后换成自己的。
//   - 登录成功发一个随机会话令牌（7 天有效），数据库只存哈希；改密码、被重置密码、被停用时，相关会话全部作废。
//   - 同一个用户名 + 来源地址连续输错 5 次，锁 5 分钟（limiter.go）。

const (
	// RootUsername 是根账号的用户名，DefaultRootPassword 是它的初始密码。
	RootUsername        = "SimpleOps"
	DefaultRootPassword = "SimpleOps"

	sessionTTL        = 7 * 24 * time.Hour
	minPasswordRunes  = 8
	maxPasswordBytes  = 72 // bcrypt 只看前 72 字节，再长没有意义
	maxDisplayNameLen = 40
)

// passwordCost 是 bcrypt 的计算强度（测试里调低以加快速度）。
var passwordCost = bcrypt.DefaultCost

// 账号相关的错误。
var (
	ErrBadCredentials  = errors.New("用户名或密码不对")
	ErrDisabled        = errors.New("账号已停用，请联系根账号")
	ErrWrongPassword   = errors.New("原密码不对")
	ErrTooManyAttempts = errors.New("密码错误次数太多")
)

// usernamePattern：3～32 位，字母、数字、点、下划线、横线，字母或数字开头。
var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{2,31}$`)

// User 是一个账号（不含密码哈希）。
type User struct {
	ID                 uint       `gorm:"primaryKey" json:"id"`
	Username           string     `json:"username"`
	DisplayName        string     `json:"display_name"`
	PasswordHash       string     `json:"-"`
	Role               Role       `json:"role"`
	IsRoot             bool       `json:"is_root"`
	MustChangePassword bool       `json:"must_change_password"`
	CreatedBy          string     `json:"created_by"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	PasswordChangedAt  *time.Time `json:"password_changed_at"`
	LastLoginAt        *time.Time `json:"last_login_at"`
	DisabledAt         *time.Time `json:"disabled_at"`
}

// TableName 指定表名。
func (User) TableName() string { return "users" }

// Session 是一次登录。
type Session struct {
	ID         uint `gorm:"primaryKey"`
	UserID     uint
	TokenHash  string
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
	IP         string
	UserAgent  string
}

// TableName 指定表名。
func (Session) TableName() string { return "user_sessions" }

// principal 把账号转成“调用者”。
func (u *User) principal(sessionID uint) *Principal {
	return &Principal{
		UserID: u.ID, Name: u.Username, DisplayName: u.DisplayName, Role: u.Role, Root: u.IsRoot,
		MustChangePassword: u.MustChangePassword, SessionID: sessionID,
	}
}

// LoginResult 是登录成功的结果：会话令牌只在这里出现一次，浏览器保存后每次请求带上。
type LoginResult struct {
	Token     string     `json:"token"`
	ExpiresAt time.Time  `json:"expires_at"`
	User      *User      `json:"user"`
	Principal *Principal `json:"-"`
}

// LoginError 是登录失败。Wait 不为 0 表示输错次数太多，要等这么久再试。
type LoginError struct {
	Err  error
	Wait time.Duration
	// Username 是存在的账号的用户名（写操作日志用）。用户名不存在时为空：
	// 不把输错的用户名记进操作日志，因为有人会把密码误输进用户名框。
	Username string
	// Locked 表示这次输错正好触发了锁定（连续输错次数到了上限）。
	Locked bool
}

func (e *LoginError) Error() string {
	if e.Wait > 0 {
		return fmt.Sprintf("%v，请 %d 分钟后再试", e.Err, int(e.Wait.Minutes())+1)
	}
	return e.Err.Error()
}

func (e *LoginError) Unwrap() error { return e.Err }

// dummyHash 用来在用户名不存在时也做一次同样耗时的比较，避免通过响应时间判断用户名是否存在。
// 强度要和真实密码一样（passwordCost），否则不存在的用户名答得更快，照样能看出来。
// 用到时才生成，测试里调低的 passwordCost 也会跟着生效。
var dummyHash = sync.OnceValue(func() []byte {
	hash, _ := bcrypt.GenerateFromPassword([]byte("not-a-real-password"), passwordCost)
	return hash
})

// Login 用用户名和密码登录。ip、userAgent 只用于记录会话来源和限制试密码。
func (s *Service) Login(ctx context.Context, username, password, ip, userAgent string) (*LoginResult, error) {
	username = strings.TrimSpace(username)
	key := strings.ToLower(username) + "|" + ip
	if wait := s.limiter.wait(key); wait > 0 {
		return nil, &LoginError{Err: ErrTooManyAttempts, Wait: wait}
	}
	var u User
	err := s.db.WithContext(ctx).Where("lower(username) = lower(?)", username).First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		bcrypt.CompareHashAndPassword(dummyHash(), []byte(password))
		locked := s.limiter.fail(key)
		return nil, &LoginError{Err: ErrBadCredentials, Locked: locked}
	}
	if err != nil {
		return nil, err
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		locked := s.limiter.fail(key)
		return nil, &LoginError{Err: ErrBadCredentials, Username: u.Username, Locked: locked}
	}
	if u.DisabledAt != nil {
		return nil, &LoginError{Err: ErrDisabled, Username: u.Username}
	}
	s.limiter.reset(key)

	raw, err := newRawToken("sess_")
	if err != nil {
		return nil, err
	}
	now := s.now()
	sess := Session{
		UserID: u.ID, TokenHash: hashToken(raw), CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(sessionTTL),
		IP: ip, UserAgent: truncate(userAgent, 200),
	}
	if err := s.db.WithContext(ctx).Create(&sess).Error; err != nil {
		return nil, err
	}
	s.db.WithContext(ctx).Model(&User{}).Where("id = ?", u.ID).Update("last_login_at", now)
	// 顺手清掉过期的会话。
	s.db.WithContext(ctx).Where("expires_at < ?", now).Delete(&Session{})
	return &LoginResult{Token: raw, ExpiresAt: sess.ExpiresAt, User: &u, Principal: u.principal(sess.ID)}, nil
}

// authenticateSession 用会话令牌找到登录的账号。账号停用、会话过期都算没有登录。
func (s *Service) authenticateSession(ctx context.Context, raw string) (*Principal, error) {
	now := s.now()
	var sess Session
	err := s.db.WithContext(ctx).Where("token_hash = ? AND expires_at > ?", hashToken(raw), now).First(&sess).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	var u User
	err = s.db.WithContext(ctx).Where("id = ? AND disabled_at IS NULL", sess.UserID).First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	// 最后活动时间每分钟最多更新一次，避免每个请求都写库。
	if now.Sub(sess.LastSeenAt) > time.Minute {
		s.db.WithContext(ctx).Model(&Session{}).Where("id = ?", sess.ID).Update("last_seen_at", now)
	}
	return u.principal(sess.ID), nil
}

// Logout 退出登录：作废这次的会话。
func (s *Service) Logout(ctx context.Context, p *Principal) error {
	if p.SessionID == 0 {
		return nil
	}
	return s.db.WithContext(ctx).Delete(&Session{}, p.SessionID).Error
}

// ChangePassword 本人修改密码：要验证原密码；改完后其它地方的登录全部作废，当前这次保留。
func (s *Service) ChangePassword(ctx context.Context, p *Principal, oldPassword, newPassword string) error {
	if p.UserID == 0 {
		return fmt.Errorf("%w：安装令牌和开发模式没有密码", ErrInvalid)
	}
	u, err := s.find(ctx, p.UserID)
	if err != nil {
		return err
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(oldPassword)) != nil {
		return ErrWrongPassword
	}
	if oldPassword == newPassword {
		return fmt.Errorf("%w：新密码不能和原密码一样", ErrInvalid)
	}
	if err := s.setPassword(ctx, u, newPassword, false); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Where("user_id = ? AND id <> ?", u.ID, p.SessionID).Delete(&Session{}).Error
}

// ListUsers 列出全部账号：根账号在最前，停用的在最后。
func (s *Service) ListUsers(ctx context.Context) ([]User, error) {
	var users []User
	err := s.db.WithContext(ctx).Order("is_root DESC, disabled_at IS NOT NULL, lower(username)").Find(&users).Error
	return users, err
}

// UserInput 是新建账号时填写的信息。
type UserInput struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        Role   `json:"role"`
	Password    string `json:"password"` // 初始密码，本人第一次登录后必须改
}

// CreateUser 新建账号（只有根账号能调用，接口层检查）。
func (s *Service) CreateUser(ctx context.Context, in UserInput, by string) (*User, error) {
	username := strings.TrimSpace(in.Username)
	if !usernamePattern.MatchString(username) {
		return nil, fmt.Errorf("%w：用户名要 3～32 位，只能用字母、数字、点、下划线和横线，并以字母或数字开头", ErrInvalid)
	}
	displayName, err := cleanDisplayName(in.DisplayName)
	if err != nil {
		return nil, err
	}
	if !in.Role.Valid() {
		return nil, fmt.Errorf("%w：角色只能是只读、运维或管理员", ErrInvalid)
	}
	if err := checkPassword(username, in.Password); err != nil {
		return nil, err
	}
	var exists int64
	if err := s.db.WithContext(ctx).Model(&User{}).Where("lower(username) = lower(?)", username).Count(&exists).Error; err != nil {
		return nil, err
	}
	if exists > 0 {
		return nil, fmt.Errorf("%w：用户名「%s」已经有人用了", ErrInvalid, username)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), passwordCost)
	if err != nil {
		return nil, err
	}
	now := s.now()
	u := User{
		Username: username, DisplayName: displayName, PasswordHash: string(hash), Role: in.Role,
		MustChangePassword: true, CreatedBy: by, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.db.WithContext(ctx).Create(&u).Error; err != nil {
		return nil, err
	}
	return &u, nil
}

// UserUpdate 是修改账号时填写的信息，没填的字段不改。
type UserUpdate struct {
	DisplayName *string `json:"display_name"`
	Role        *Role   `json:"role"`
	Disabled    *bool   `json:"disabled"`
}

// UpdateUser 修改显示名、角色，或者停用 / 重新启用账号。根账号只能改显示名。停用后它的登录立即作废。
func (s *Service) UpdateUser(ctx context.Context, id uint, in UserUpdate) (*User, error) {
	u, err := s.find(ctx, id)
	if err != nil {
		return nil, err
	}
	updates := map[string]any{"updated_at": s.now()}
	if in.DisplayName != nil {
		name, err := cleanDisplayName(*in.DisplayName)
		if err != nil {
			return nil, err
		}
		updates["display_name"], u.DisplayName = name, name
	}
	if in.Role != nil && *in.Role != u.Role {
		if u.IsRoot {
			return nil, fmt.Errorf("%w：根账号的角色不能改", ErrInvalid)
		}
		if !in.Role.Valid() {
			return nil, fmt.Errorf("%w：角色只能是只读、运维或管理员", ErrInvalid)
		}
		updates["role"], u.Role = *in.Role, *in.Role
	}
	if in.Disabled != nil && *in.Disabled != (u.DisabledAt != nil) {
		if u.IsRoot {
			return nil, fmt.Errorf("%w：根账号不能停用", ErrInvalid)
		}
		if *in.Disabled {
			now := s.now()
			updates["disabled_at"], u.DisabledAt = now, &now
		} else {
			updates["disabled_at"], u.DisabledAt = nil, nil
		}
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&User{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return err
		}
		if u.DisabledAt != nil {
			return tx.Where("user_id = ?", id).Delete(&Session{}).Error
		}
		return nil
	})
	return u, err
}

// ResetPassword 根账号给别人重置密码：对方的登录全部作废，下次用新密码登录后必须再改成自己的。
// 根账号自己的密码只能本人改（ChangePassword），忘了就在服务器上重置（ResetRoot）。
func (s *Service) ResetPassword(ctx context.Context, id uint, password string) (*User, error) {
	u, err := s.find(ctx, id)
	if err != nil {
		return nil, err
	}
	if u.IsRoot {
		return nil, fmt.Errorf("%w：根账号的密码请本人在“修改密码”里改；忘了密码在服务器上执行 reset-root-password.sh", ErrInvalid)
	}
	if err := s.setPassword(ctx, u, password, true); err != nil {
		return nil, err
	}
	return u, s.db.WithContext(ctx).Where("user_id = ?", u.ID).Delete(&Session{}).Error
}

// EnsureRoot 在没有根账号时建一个（用户名、密码都是 SimpleOps，不强制改密码）。返回是否新建了。
func (s *Service) EnsureRoot(ctx context.Context) (bool, error) {
	var n int64
	if err := s.db.WithContext(ctx).Model(&User{}).Where("is_root").Count(&n).Error; err != nil {
		return false, err
	}
	if n > 0 {
		return false, nil
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(DefaultRootPassword), passwordCost)
	if err != nil {
		return false, err
	}
	now := s.now()
	root := User{
		Username: RootUsername, PasswordHash: string(hash), Role: RoleAdmin, IsRoot: true,
		CreatedBy: "系统", CreatedAt: now, UpdatedAt: now,
	}
	return true, s.db.WithContext(ctx).Create(&root).Error
}

// Root 返回根账号。
func (s *Service) Root(ctx context.Context) (*User, error) {
	var root User
	if err := s.db.WithContext(ctx).Where("is_root").First(&root).Error; err != nil {
		return nil, err
	}
	return &root, nil
}

// ResetRoot 把根账号的密码恢复成 SimpleOps（改过又忘了时在服务器上用），并作废它的全部登录。
func (s *Service) ResetRoot(ctx context.Context) error {
	if _, err := s.EnsureRoot(ctx); err != nil {
		return err
	}
	var root User
	if err := s.db.WithContext(ctx).Where("is_root").First(&root).Error; err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(DefaultRootPassword), passwordCost)
	if err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&User{}).Where("id = ?", root.ID).Updates(map[string]any{
			"password_hash": string(hash), "must_change_password": false, "disabled_at": nil, "updated_at": s.now(),
		}).Error; err != nil {
			return err
		}
		return tx.Where("user_id = ?", root.ID).Delete(&Session{}).Error
	})
}

// setPassword 检查并保存新密码。mustChange 为 true 表示这是别人给的密码，本人登录后必须再改。
func (s *Service) setPassword(ctx context.Context, u *User, password string, mustChange bool) error {
	if err := checkPassword(u.Username, password); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), passwordCost)
	if err != nil {
		return err
	}
	now := s.now()
	u.MustChangePassword, u.PasswordChangedAt = mustChange, &now
	return s.db.WithContext(ctx).Model(&User{}).Where("id = ?", u.ID).Updates(map[string]any{
		"password_hash": string(hash), "must_change_password": mustChange, "password_changed_at": now, "updated_at": now,
	}).Error
}

func (s *Service) find(ctx context.Context, id uint) (*User, error) {
	var u User
	if err := s.db.WithContext(ctx).First(&u, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &u, nil
}

// checkPassword 检查密码是否符合要求：至少 8 位、不超过 72 字节、不能和用户名相同、不能是初始密码。
func checkPassword(username, password string) error {
	switch {
	case utf8.RuneCountInString(password) < minPasswordRunes:
		return fmt.Errorf("%w：密码至少 %d 位", ErrInvalid, minPasswordRunes)
	case len(password) > maxPasswordBytes:
		return fmt.Errorf("%w：密码太长（最多 %d 个字节）", ErrInvalid, maxPasswordBytes)
	case strings.EqualFold(password, username):
		return fmt.Errorf("%w：密码不能和用户名相同", ErrInvalid)
	case strings.EqualFold(password, DefaultRootPassword):
		return fmt.Errorf("%w：不能用初始密码 %s", ErrInvalid, DefaultRootPassword)
	}
	return nil
}

func cleanDisplayName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > maxDisplayNameLen {
		return "", fmt.Errorf("%w：显示名不能超过 %d 个字", ErrInvalid, maxDisplayNameLen)
	}
	return name, nil
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}

// VerifyRootPassword 核对根账号的密码（更换数据库地址这类大动作之前再确认一次是本人）。
func (s *Service) VerifyRootPassword(ctx context.Context, password string) error {
	root, err := s.Root(ctx)
	if err != nil {
		return err
	}
	if bcrypt.CompareHashAndPassword([]byte(root.PasswordHash), []byte(password)) != nil {
		return ErrWrongRootPassword
	}
	return nil
}

// ErrWrongRootPassword 表示根账号密码不对。
var ErrWrongRootPassword = errors.New("根账号密码不对")
