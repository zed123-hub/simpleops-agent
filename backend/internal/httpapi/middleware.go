package httpapi

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/access"
)

// gin.Context 里存放的键。
const (
	ctxPrincipal = "simpleops.principal" // 调用者（*access.Principal）
	ctxAudited   = "simpleops.audited"   // 处理函数已经写了具体的操作日志
)

// allowedBeforePasswordChange 是还没改初始密码时也能调用的接口：看自己是谁、改密码、退出登录。
var allowedBeforePasswordChange = map[string]bool{
	"GET /api/v1/me": true, "PUT /api/v1/me/password": true, "POST /api/v1/auth/logout": true,
}

// authenticate 校验登录：请求头必须带 "Authorization: Bearer <会话令牌或安装令牌>"。
// 没有配置安装令牌时（只适合本机开发）不用登录，所有人都当根账号。
// 还在用初始密码（或被重置的密码）的账号，改密码之前只能调用 allowedBeforePasswordChange 里的接口。
func (h *Handlers) authenticate() gin.HandlerFunc {
	return func(c *gin.Context) {
		if h.Access == nil {
			c.Set(ctxPrincipal, &access.Principal{Name: "本机开发", Role: access.RoleAdmin, Root: true, Dev: true})
			c.Next()
			return
		}
		given := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
		p, err := h.Access.Authenticate(c.Request.Context(), given)
		if errors.Is(err, access.ErrUnauthorized) {
			errorJSON(c, http.StatusUnauthorized, err.Error())
			return
		}
		if err != nil {
			errorJSON(c, http.StatusInternalServerError, "校验登录失败："+err.Error())
			return
		}
		if p.MustChangePassword && !allowedBeforePasswordChange[c.Request.Method+" "+c.FullPath()] {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "请先修改初始密码", "code": "must_change_password"})
			return
		}
		c.Set(ctxPrincipal, p)
		c.Next()
	}
}

// needRoot 要求调用者是根账号（用户管理）。
func needRoot() gin.HandlerFunc { return needRootTo("只有根账号能管理用户") }

// needRootTo 要求调用者是根账号，不是时用 message 说明。
func needRootTo(message string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !principalOf(c).Root {
			errorJSON(c, http.StatusForbidden, message)
			return
		}
		c.Next()
	}
}

// need 要求调用者至少是某个角色。
func need(role access.Role) gin.HandlerFunc {
	return func(c *gin.Context) {
		if p := principalOf(c); !p.Role.Allows(role) {
			errorJSON(c, http.StatusForbidden, fmt.Sprintf("这个操作需要「%s」或更高的角色，你的角色是「%s」", role.Label(), p.Role.Label()))
			return
		}
		c.Next()
	}
}

// principalOf 返回调用者。
func principalOf(c *gin.Context) *access.Principal {
	if v, ok := c.Get(ctxPrincipal); ok {
		if p, ok := v.(*access.Principal); ok {
			return p
		}
	}
	return &access.Principal{Name: "未知", Role: access.RoleViewer}
}

// actorOf 返回操作日志里的“操作人”：登录的用户名；脚本用安装令牌调用时再加上请求头 X-Operator 里的说明
// （用 encodeURIComponent 编码，因为请求头里不能直接放中文）。
func actorOf(c *gin.Context) string {
	operator, err := url.QueryUnescape(c.GetHeader("X-Operator"))
	if err != nil {
		operator = ""
	}
	return principalOf(c).Actor(operator)
}

// operatorFrom 返回记在技能、工具开关、故障上的“操作人”：登录的用户名。
// 请求体里的 operator / resolved_by 是旧版页面填的名字，只在用安装令牌（脚本）或开发模式时作为补充说明。
func operatorFrom(c *gin.Context, fromBody string) string {
	if c.GetHeader("X-Operator") != "" || fromBody == "" {
		return actorOf(c)
	}
	return principalOf(c).Actor(fromBody)
}

// audit 写一条具体的操作日志（例如“删除文档《磁盘满处理》”）。detail 里不能放 key、密码。
// 写失败只记服务日志，不影响操作本身。
func (h *Handlers) audit(c *gin.Context, action, targetType, targetID, summary string, detail any) {
	c.Set(ctxAudited, true)
	if h.Access == nil {
		return
	}
	err := h.Access.Record(c.Request.Context(), access.Entry{
		Actor: actorOf(c), Role: principalOf(c).Role, Action: action,
		TargetType: targetType, TargetID: targetID, Summary: summary, IP: c.ClientIP(),
	}, detail)
	if err != nil {
		log.Printf("写操作日志失败：%v", err)
	}
}

// auditFallback 给没有写具体日志的修改类请求补一条通用日志（按路由查中文说明），保证修改操作都有记录。
// 只记路径和结果，不记请求体（里面可能有 key、密码）。
func (h *Handlers) auditFallback() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		if c.Request.Method == http.MethodGet || c.Writer.Status() >= 400 || c.GetBool(ctxAudited) || h.Access == nil {
			return
		}
		route := c.Request.Method + " " + strings.TrimPrefix(c.FullPath(), "/api/v1")
		summary, ok := routeSummaries[route]
		if !ok {
			return // 提问、停止回答这类不算修改配置的操作不记
		}
		targetID := c.Param("id")
		if targetID != "" {
			summary += " #" + targetID
		}
		if err := h.Access.Record(c.Request.Context(), access.Entry{
			Actor: actorOf(c), Role: principalOf(c).Role, Action: routeAction(route), TargetID: targetID,
			Summary: summary, IP: c.ClientIP(),
		}, nil); err != nil {
			log.Printf("写操作日志失败：%v", err)
		}
	}
}

// routeAction 把接口路由转成操作类型（和处理函数里写的 knowledge.document.create 风格一致，便于按前缀筛选）：
// 去掉路径参数，用点连起来，再加上动作。例如 "PUT /model/profiles/:id/default" → "model.profiles.default.update"。
func routeAction(route string) string {
	method, path, _ := strings.Cut(route, " ")
	var parts []string
	for _, seg := range strings.Split(strings.Trim(path, "/"), "/") {
		if seg != "" && !strings.HasPrefix(seg, ":") {
			parts = append(parts, seg)
		}
	}
	verb := map[string]string{http.MethodPost: "create", http.MethodPut: "update", http.MethodPatch: "update", http.MethodDelete: "delete"}[method]
	if verb == "" {
		verb = strings.ToLower(method)
	}
	return strings.Join(append(parts, verb), ".")
}

// routeSummaries 是修改类接口的中文说明（通用操作日志用）。知识库、账号等在处理函数里写更具体的日志。
var routeSummaries = map[string]string{
	"PUT /inventory":                        "替换资源登记",
	"POST /inventory/changes":               "修改资源登记",
	"POST /mcp/probe":                       "试连 MCP 服务",
	"POST /notify/channels/test":            "发通知渠道测试消息",
	"PUT /credentials/:name":                "保存凭据",
	"DELETE /credentials/:name":             "删除凭据",
	"POST /model/profiles":                  "新增模型配置",
	"PUT /model/profiles/:id":               "修改模型配置",
	"DELETE /model/profiles/:id":            "删除模型配置",
	"PUT /model/profiles/:id/default":       "设为默认模型",
	"PUT /capabilities":                     "修改工具开关",
	"POST /skills":                          "新建技能",
	"PUT /skills/:id":                       "修改技能",
	"PATCH /skills/:id":                     "启用或停用技能",
	"DELETE /skills/:id":                    "删除技能",
	"PUT /folders/:id/skills":               "修改文件夹默认技能",
	"POST /incidents/:id/resolve":           "解决故障",
	"POST /incidents/:id/investigate":       "重新调查故障",
	"DELETE /conversations/:id":             "删除会话",
	"DELETE /folders/:id":                   "删除会话文件夹",
	"PUT /knowledge/settings/embedding":     "修改知识库向量模型",
	"DELETE /knowledge/settings/embedding":  "停用知识库向量模型",
	"PUT /knowledge/settings/rerank":        "修改知识库重排模型",
	"PUT /knowledge/settings/retrieval":     "修改知识库检索参数",
	"POST /knowledge/eval-cases":            "新增检索评估问题",
	"PUT /knowledge/eval-cases/:id":         "修改检索评估问题",
	"DELETE /knowledge/eval-cases/:id":      "删除检索评估问题",
	"POST /knowledge/documents/:id/reindex": "重建文档索引",
	"POST /knowledge/folders":               "新建知识库目录",
	"PATCH /knowledge/folders/:id":          "重命名知识库目录",
	"POST /knowledge/folders/:id/move":      "移动知识库目录",
	"POST /knowledge/documents/:id/move":    "移动知识库文档",
	"PATCH /knowledge/documents/:id":        "修改知识库文档属性",
	"POST /knowledge/documents/:id/verify":  "标记文档已核实",
	"POST /knowledge/git-sources/test":      "测试 Git 来源连接",
	"POST /settings/vendor-docs/test":       "试查外部官方资料",
}

// requestLogger 记录每个请求的方法、路径、状态码和耗时。
// 只记录路径，不记录请求体和请求头，避免把问题内容或令牌写进日志。
func requestLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		started := time.Now()
		c.Next()
		if c.Request.URL.Path == "/healthz" {
			return
		}
		log.Printf("%s %s %d %s", c.Request.Method, c.Request.URL.Path, c.Writer.Status(), time.Since(started).Round(time.Millisecond))
	}
}
