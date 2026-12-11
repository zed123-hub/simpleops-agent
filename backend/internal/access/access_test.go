package access

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

func init() { passwordCost = bcrypt.MinCost } // 测试里调低 bcrypt 强度，加快速度

func TestInstallTokenAndRoles(t *testing.T) {
	db := storagetest.Gorm(t)
	svc := NewService(db, "install-secret")
	ctx := context.Background()

	p, err := svc.Authenticate(ctx, "install-secret")
	if err != nil || !p.Install || p.Role != RoleAdmin || p.Root {
		t.Fatalf("安装令牌应该是管理员、但不是根账号：%+v %v", p, err)
	}
	if _, err := svc.Authenticate(ctx, "wrong"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("错误令牌应该被拒绝：%v", err)
	}
	if !RoleOperator.Allows(RoleViewer) || RoleOperator.Allows(RoleAdmin) {
		t.Fatal("角色高低比较不对")
	}
	if got := (Principal{Name: "安装令牌", Install: true}).Actor("部署脚本"); got != "安装令牌（部署脚本）" {
		t.Fatalf("脚本用安装令牌时操作人要带上说明：%s", got)
	}
	if got := (Principal{Name: "zhangsan"}).Actor("别人"); got != "zhangsan" {
		t.Fatalf("登录用户的操作人就是用户名：%s", got)
	}
	dev, _ := NewService(db, "").Authenticate(ctx, "")
	if !dev.Dev || !dev.Root {
		t.Fatalf("开发模式应该当根账号：%+v", dev)
	}
}

func TestRootAccountAndLogin(t *testing.T) {
	db := storagetest.Gorm(t)
	svc := NewService(db, "install-secret")
	ctx := context.Background()

	created, err := svc.EnsureRoot(ctx)
	if err != nil || !created {
		t.Fatalf("第一次启动应该建根账号：%v %v", created, err)
	}
	if again, _ := svc.EnsureRoot(ctx); again {
		t.Fatal("已经有根账号时不应该再建")
	}
	var hash string
	db.Raw(`SELECT password_hash FROM users WHERE is_root`).Scan(&hash)
	if hash == "" || strings.Contains(hash, DefaultRootPassword) {
		t.Fatal("数据库里只能存密码哈希")
	}

	// 用户名不分大小写；登录后拿到会话令牌。根账号的初始密码是 SimpleOps，不强制改。
	res, err := svc.Login(ctx, "simpleops", DefaultRootPassword, "10.0.0.1", "test")
	if err != nil || !strings.HasPrefix(res.Token, "sess_") {
		t.Fatalf("根账号初始密码应该能登录：%+v %v", res, err)
	}
	p, err := svc.Authenticate(ctx, res.Token)
	if err != nil || !p.Root || p.Role != RoleAdmin || p.MustChangePassword || p.Name != RootUsername {
		t.Fatalf("会话应该对应根账号、不要求改密码：%+v %v", p, err)
	}
	var stored string
	db.Raw(`SELECT token_hash FROM user_sessions WHERE id = ?`, p.SessionID).Scan(&stored)
	if stored == res.Token {
		t.Fatal("数据库里只能存会话令牌的哈希")
	}

	// 根账号想改时可以自己改：原密码要对、新密码要合规；改完后其它地方的登录作废，当前这次保留。
	other, _ := svc.Login(ctx, RootUsername, DefaultRootPassword, "10.0.0.2", "test")
	if err := svc.ChangePassword(ctx, p, "wrong-old", "Str0ng-pass"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("原密码不对应该拒绝：%v", err)
	}
	for _, bad := range []string{"short", "simpleops", "SimpleOps"} {
		if err := svc.ChangePassword(ctx, p, DefaultRootPassword, bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("新密码 %q 应该被拒绝：%v", bad, err)
		}
	}
	if err := svc.ChangePassword(ctx, p, DefaultRootPassword, "Str0ng-pass"); err != nil {
		t.Fatal(err)
	}
	if p, err := svc.Authenticate(ctx, res.Token); err != nil || p.MustChangePassword {
		t.Fatalf("改完密码后当前登录应该保留、不再要求改密码：%+v %v", p, err)
	}
	if _, err := svc.Authenticate(ctx, other.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("改密码后其它地方的登录应该作废：%v", err)
	}
	if _, err := svc.Login(ctx, RootUsername, DefaultRootPassword, "10.0.0.1", "test"); !errors.Is(err, ErrBadCredentials) {
		t.Fatalf("旧密码不能再登录：%v", err)
	}

	// 退出登录。
	if err := svc.Logout(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, res.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("退出后会话应该作废：%v", err)
	}

	// 忘记密码：在服务器上重置回初始密码，又要求改密码。
	if err := svc.ResetRoot(ctx); err != nil {
		t.Fatal(err)
	}
	res, err = svc.Login(ctx, RootUsername, DefaultRootPassword, "10.0.0.1", "test")
	if err != nil || res.Principal.MustChangePassword {
		t.Fatalf("恢复后应该能用 SimpleOps 登录、不要求改密码：%+v %v", res, err)
	}
}

func TestUserManagement(t *testing.T) {
	db := storagetest.Gorm(t)
	svc := NewService(db, "install-secret")
	ctx := context.Background()
	svc.EnsureRoot(ctx)

	for _, bad := range []UserInput{
		{Username: "a", Role: RoleViewer, Password: "Init-pass1"},         // 用户名太短
		{Username: "张三", Role: RoleViewer, Password: "Init-pass1"},        // 用户名只能用字母数字
		{Username: "zhangsan", Role: "boss", Password: "Init-pass1"},      // 角色不对
		{Username: "zhangsan", Role: RoleViewer, Password: "1234567"},     // 密码太短
		{Username: "SIMPLEOPS", Role: RoleViewer, Password: "Init-pass1"}, // 用户名不分大小写重复
	} {
		if _, err := svc.CreateUser(ctx, bad, RootUsername); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%+v 应该被拒绝：%v", bad, err)
		}
	}
	u, err := svc.CreateUser(ctx, UserInput{Username: "zhangsan", DisplayName: "张三", Role: RoleOperator, Password: "Init-pass1"}, RootUsername)
	if err != nil || !u.MustChangePassword || u.IsRoot {
		t.Fatalf("新建账号应该要求第一次登录改密码：%+v %v", u, err)
	}
	res, err := svc.Login(ctx, "zhangsan", "Init-pass1", "10.0.0.3", "test")
	if err != nil || res.Principal.Role != RoleOperator || res.Principal.Root || res.Principal.Actor("") != "zhangsan" {
		t.Fatalf("运维账号登录：%+v %v", res, err)
	}

	// 改角色立即生效（每次请求都重新读账号）。
	viewer := RoleViewer
	if _, err := svc.UpdateUser(ctx, u.ID, UserUpdate{Role: &viewer}); err != nil {
		t.Fatal(err)
	}
	if p, _ := svc.Authenticate(ctx, res.Token); p.Role != RoleViewer {
		t.Fatalf("改角色应该立即生效：%+v", p)
	}
	// 重置密码：原来的登录作废，又要求改密码。
	if _, err := svc.ResetPassword(ctx, u.ID, "Reset-pass2"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, res.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("重置密码后原来的登录应该作废：%v", err)
	}
	res, _ = svc.Login(ctx, "zhangsan", "Reset-pass2", "10.0.0.3", "test")
	if !res.Principal.MustChangePassword {
		t.Fatal("被重置的密码登录后必须再改")
	}
	// 停用：登录立即作废，也不能再登录。
	yes := true
	if _, err := svc.UpdateUser(ctx, u.ID, UserUpdate{Disabled: &yes}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, res.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("停用后原来的登录应该作废：%v", err)
	}
	if _, err := svc.Login(ctx, "zhangsan", "Reset-pass2", "10.0.0.3", "test"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("停用的账号不能登录：%v", err)
	}

	// 根账号不能改角色、不能停用、不能被重置密码（只能本人改或在服务器上重置）。
	users, _ := svc.ListUsers(ctx)
	if len(users) != 2 || !users[0].IsRoot {
		t.Fatalf("列表里根账号在最前：%+v", users)
	}
	root := users[0].ID
	if _, err := svc.UpdateUser(ctx, root, UserUpdate{Role: &viewer}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("根账号不能改角色：%v", err)
	}
	if _, err := svc.UpdateUser(ctx, root, UserUpdate{Disabled: &yes}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("根账号不能停用：%v", err)
	}
	if _, err := svc.ResetPassword(ctx, root, "Reset-pass3"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("根账号的密码不能被重置：%v", err)
	}
}

func TestLoginLockAfterRepeatedFailures(t *testing.T) {
	db := storagetest.Gorm(t)
	svc := NewService(db, "install-secret")
	ctx := context.Background()
	svc.EnsureRoot(ctx)
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	svc.limiter.now = func() time.Time { return now }

	for i := 0; i < maxLoginFails; i++ {
		svc.Login(ctx, RootUsername, "wrong", "10.0.0.9", "test")
	}
	_, err := svc.Login(ctx, RootUsername, DefaultRootPassword, "10.0.0.9", "test")
	var le *LoginError
	if !errors.As(err, &le) || le.Wait <= 0 {
		t.Fatalf("连续输错 5 次后密码对了也要先等：%v", err)
	}
	if _, err := svc.Login(ctx, RootUsername, DefaultRootPassword, "10.0.0.10", "test"); err != nil {
		t.Fatalf("别的来源地址不受影响：%v", err)
	}
	now = now.Add(loginLockFor + time.Second)
	if _, err := svc.Login(ctx, RootUsername, DefaultRootPassword, "10.0.0.9", "test"); err != nil {
		t.Fatalf("锁定时间过了应该能登录：%v", err)
	}
}

func TestAuditLog(t *testing.T) {
	db := storagetest.Gorm(t)
	svc := NewService(db, "x")
	ctx := context.Background()
	if err := svc.Record(ctx, Entry{Actor: "张三", Role: RoleOperator, Action: "knowledge.document.delete",
		TargetType: "document", TargetID: "3", Summary: "删除文档《磁盘满处理》", IP: "127.0.0.1"}, map[string]any{"title": "磁盘满处理"}); err != nil {
		t.Fatal(err)
	}
	svc.Record(ctx, Entry{Actor: "安装令牌（李四）", Role: RoleAdmin, Action: "model.profile.update", Summary: "修改模型"}, nil)
	logs, err := svc.ListLogs(ctx, LogFilter{Action: "knowledge."})
	if err != nil || len(logs) != 1 || logs[0].Summary != "删除文档《磁盘满处理》" {
		t.Fatalf("按动作筛选：%+v %v", logs, err)
	}
	logs, _ = svc.ListLogs(ctx, LogFilter{Actor: "李四"})
	if len(logs) != 1 {
		t.Fatalf("按操作人筛选：%+v", logs)
	}
	if err := db.Exec(`DELETE FROM audit_logs`).Error; err == nil {
		t.Fatal("操作日志不能删除")
	}
}
