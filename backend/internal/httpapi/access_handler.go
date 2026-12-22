package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/access"
)

// 登录、账号和操作日志接口（设计见 docs/design/12 4.2 节）。
//   - 登录：POST /auth/login 不需要登录；
//   - 自己：GET /me、PUT /me/password、POST /auth/logout，任何登录的人都能用（包括还没改初始密码的）；
//   - 用户管理：/users，只有根账号能用；
//   - 操作日志：/audit-logs，管理员。

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// login POST /auth/login：返回的 token 是会话令牌，页面保存后每次请求放在 Authorization: Bearer 里。
func (h *Handlers) login(c *gin.Context) {
	if !h.accessReady(c) {
		return
	}
	var req loginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	res, err := h.Access.Login(c.Request.Context(), req.Username, req.Password, c.ClientIP(), c.GetHeader("User-Agent"))
	var loginErr *access.LoginError
	if errors.As(err, &loginErr) {
		log.Printf("登录失败：用户名 %q，来源 %s：%v", truncateForLog(req.Username), c.ClientIP(), loginErr)
		h.auditLoginFailure(c, loginErr)
		status := http.StatusUnauthorized
		if loginErr.Wait > 0 {
			status = http.StatusTooManyRequests
		} else if errors.Is(loginErr, access.ErrDisabled) {
			status = http.StatusForbidden
		}
		errorJSON(c, status, loginErr.Error())
		return
	}
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, "登录失败："+err.Error())
		return
	}
	c.Set(ctxPrincipal, res.Principal)
	h.audit(c, "auth.login", "user", strconv.Itoa(int(res.User.ID)), "登录", nil)
	c.JSON(http.StatusOK, gin.H{"token": res.Token, "expires_at": res.ExpiresAt, "me": h.meView(c, res.Principal)})
}

// auditLoginFailure 把登录失败记进操作日志（登录本身不需要登录，所以单独写）。
//   - 密码错误、账号已停用：记一条，操作人是那个账号；连续输错触发锁定时注明；
//   - 用户名不存在：只记“用户名不存在”，不记输入的用户名（有人会把密码误输进用户名框）；
//   - 锁定期间的尝试不记（服务日志里有），免得有人刷接口把操作日志刷满。
func (h *Handlers) auditLoginFailure(c *gin.Context, e *access.LoginError) {
	if e.Wait > 0 || h.Access == nil {
		return
	}
	actor, summary := e.Username, "登录失败："+e.Err.Error()
	if actor == "" {
		actor, summary = "（不存在的用户名）", "登录失败：用户名不存在"
	}
	if e.Locked {
		summary += "（连续输错次数太多，这个用户名在这个地址上暂时锁定）"
	}
	c.Set(ctxAudited, true)
	if err := h.Access.Record(c.Request.Context(), access.Entry{
		Actor: actor, Action: "auth.login.failed", TargetType: "user", Summary: summary, IP: c.ClientIP(),
	}, nil); err != nil {
		log.Printf("写操作日志失败：%v", err)
	}
}

// logout POST /auth/logout：作废当前登录。
func (h *Handlers) logout(c *gin.Context) {
	if !h.accessReady(c) {
		return
	}
	p := principalOf(c)
	if err := h.Access.Logout(c.Request.Context(), p); err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	if p.UserID != 0 {
		h.audit(c, "auth.logout", "user", strconv.Itoa(int(p.UserID)), "退出登录", nil)
	}
	c.Status(http.StatusNoContent)
}

// meView 是 GET /me 返回的内容（登录、改密码的响应里也带一份）：页面按角色隐藏没有权限的功能，
// 按 root 决定显不显示“用户管理”。
// 根账号还在用初始密码时，给根账号和管理员带上 root_default_password，页面顶部一直显示红色提醒
// （不强制改）；改完密码后的响应里就没有了，红条随之消失。普通账号管不了这件事，不告诉；
// 服务器脚本用的安装令牌也不需要。
func (h *Handlers) meView(c *gin.Context, p *access.Principal) gin.H {
	view := gin.H{
		"user_id": p.UserID, "name": p.Name, "display_name": p.DisplayName,
		"role": p.Role, "role_label": p.Role.Label(), "root": p.Root,
		"must_change_password": p.MustChangePassword, "install": p.Install, "dev": p.Dev,
		// 可以关掉的功能：页面据此决定显示不显示入口
		"features": gin.H{"dev_assistant": h.DevWorks != nil, "user_memory": h.UserMemory != nil},
	}
	if h.Access != nil && !p.Install && p.Role.Allows(access.RoleAdmin) {
		if def, err := h.Access.RootUsesDefaultPassword(c.Request.Context()); err == nil && def {
			view["root_default_password"] = true
		}
	}
	return view
}

// getMe GET /me：当前登录的是谁、什么角色。
func (h *Handlers) getMe(c *gin.Context) {
	c.JSON(http.StatusOK, h.meView(c, principalOf(c)))
}

type passwordRequest struct {
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
}

// changeMyPassword PUT /me/password：本人改密码（第一次登录时必须先改）。其它地方的登录会被作废。
func (h *Handlers) changeMyPassword(c *gin.Context) {
	if !h.accessReady(c) {
		return
	}
	var req passwordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	p := principalOf(c)
	if err := h.Access.ChangePassword(c.Request.Context(), p, req.OldPassword, req.NewPassword); err != nil {
		accessError(c, err)
		return
	}
	h.audit(c, "auth.password.change", "user", strconv.Itoa(int(p.UserID)), "修改自己的密码", nil)
	changed := *p
	changed.MustChangePassword = false
	c.JSON(http.StatusOK, h.meView(c, &changed))
}

func accessError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, access.ErrNotFound):
		errorJSON(c, http.StatusNotFound, err.Error())
	default:
		errorJSON(c, http.StatusBadRequest, err.Error())
	}
}

// listUsers GET /users（根账号）
func (h *Handlers) listUsers(c *gin.Context) {
	if !h.accessReady(c) {
		return
	}
	users, err := h.Access.ListUsers(c.Request.Context())
	if err != nil {
		accessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"users": users})
}

// createUser POST /users（根账号）：初始密码由根账号定，对方第一次登录后必须改。
func (h *Handlers) createUser(c *gin.Context) {
	if !h.accessReady(c) {
		return
	}
	var req access.UserInput
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	u, err := h.Access.CreateUser(c.Request.Context(), req, actorOf(c))
	if err != nil {
		accessError(c, err)
		return
	}
	h.audit(c, "access.user.create", "user", strconv.Itoa(int(u.ID)),
		fmt.Sprintf("新建账号「%s」（%s）", u.Username, u.Role.Label()), nil)
	c.JSON(http.StatusCreated, u)
}

// updateUser PATCH /users/:id {display_name?, role?, disabled?}（根账号）
func (h *Handlers) updateUser(c *gin.Context) {
	if !h.accessReady(c) {
		return
	}
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req access.UserUpdate
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	u, err := h.Access.UpdateUser(c.Request.Context(), id, req)
	if err != nil {
		accessError(c, err)
		return
	}
	var changes []string
	if req.Role != nil {
		changes = append(changes, "角色改为「"+u.Role.Label()+"」")
	}
	if req.Disabled != nil {
		changes = append(changes, map[bool]string{true: "停用", false: "重新启用"}[*req.Disabled])
	}
	if req.DisplayName != nil {
		changes = append(changes, "显示名改为「"+u.DisplayName+"」")
	}
	h.audit(c, "access.user.update", "user", strconv.Itoa(int(id)),
		fmt.Sprintf("修改账号「%s」：%s", u.Username, strings.Join(changes, "、")), nil)
	c.JSON(http.StatusOK, u)
}

type resetPasswordRequest struct {
	Password string `json:"password"`
}

// resetUserPassword PUT /users/:id/password {password}（根账号）：对方的登录全部作废，下次登录后必须再改。
func (h *Handlers) resetUserPassword(c *gin.Context) {
	if !h.accessReady(c) {
		return
	}
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req resetPasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	u, err := h.Access.ResetPassword(c.Request.Context(), id, req.Password)
	if err != nil {
		accessError(c, err)
		return
	}
	h.audit(c, "access.user.password", "user", strconv.Itoa(int(id)), fmt.Sprintf("重置账号「%s」的密码", u.Username), nil)
	c.JSON(http.StatusOK, u)
}

// truncateForLog 截短写进服务日志的用户名，防止有人用超长用户名刷日志。
func truncateForLog(s string) string {
	if len(s) > 64 {
		return s[:64] + "…"
	}
	return s
}

// listAuditLogs GET /audit-logs?actor=&action=&from=&to=&before_id=&limit=（from、to 是 RFC 3339 时间）
func (h *Handlers) listAuditLogs(c *gin.Context) {
	if !h.accessReady(c) {
		return
	}
	f := access.LogFilter{Actor: c.Query("actor"), Action: c.Query("action")}
	for key, dst := range map[string]*time.Time{"from": &f.From, "to": &f.To} {
		if raw := c.Query(key); raw != "" {
			t, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				errorJSON(c, http.StatusBadRequest, key+" 要用 RFC 3339 时间格式")
				return
			}
			*dst = t
		}
	}
	if raw := c.Query("before_id"); raw != "" {
		n, _ := strconv.ParseUint(raw, 10, 64)
		f.BeforeID = uint(n)
	}
	f.Limit, _ = strconv.Atoi(c.Query("limit"))
	logs, err := h.Access.ListLogs(c.Request.Context(), f)
	if err != nil {
		accessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"logs": logs})
}

// DatabaseInfo 返回“设定 › 数据库”页面的信息（storage.Inspector 实现了它）。
type DatabaseInfo interface {
	Info(ctx context.Context) (any, error)
}

// getDatabaseInfo GET /database：版本、迁移、大小、连接池、最近一次备份。
func (h *Handlers) getDatabaseInfo(c *gin.Context) {
	if h.Database == nil {
		errorJSON(c, http.StatusNotFound, "没有提供数据库信息")
		return
	}
	info, err := h.Database.Info(c.Request.Context())
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, info)
}

// accessReady 检查账号服务是否可用（正常启动时总是有；只在组装不全的测试里会缺）。
func (h *Handlers) accessReady(c *gin.Context) bool {
	if h.Access == nil {
		errorJSON(c, http.StatusServiceUnavailable, "账号和操作日志服务没有启用")
		return false
	}
	return true
}
