package httpapi

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/kbmcp"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
)

// 知识库平台（SimpleOps Knowledge，cmd/simpleops-knowledge）的路由。
//
// 知识库平台是单独安装、单独运行的程序：自己的网页、登录、账号、数据库。它复用这个包里知识库相关的处理函数，
// 但路由和 Agent 完全分开（NewRouter 里没有知识库的接口）。对外有三种用法：
//   - 网页：知识库页面、设定（向量 / 重排 / 图片理解模型、检索参数）、项目和库、接口令牌、用户、操作日志；
//   - MCP（/mcp）：search + fetch，别的 Agent、工具接这个知识库用（要接口令牌，只读角色就够）；
//   - 给程序用的写入接口（/api/v1/knowledge/integration/…）：SimpleOps Agent 发布故障复盘草稿、开发资料（令牌角色要“运维”）。

// KnowledgeSite 是知识库平台自己的信息。
type KnowledgeSite struct {
	Version   string
	PublicURL string       // 用户浏览器打开知识库平台的地址（config.yaml 的 server.public_url）
	MCP       http.Handler // /mcp 的处理器（kbmcp.Handler）
}

// NewKnowledgeRouter 注册知识库平台的所有路由。
func NewKnowledgeRouter(h *Handlers) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.MaxMultipartMemory = 8 << 20
	if err := router.SetTrustedProxies(h.TrustedProxies); err != nil {
		log.Printf("警告：server.trusted_proxies 写法不对（%v），不认任何 X-Forwarded-For", err)
		router.SetTrustedProxies(nil)
	}
	router.Use(gin.Recovery(), requestLogger())

	router.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok", "product": "simpleops-knowledge"}) })
	router.POST("/api/v1/auth/login", h.login)

	// MCP：要令牌（只读角色就够）。不进操作日志（检索不是修改）。
	if h.KB != nil && h.KB.MCP != nil {
		mcp := router.Group("/mcp", h.authenticate(), need(access.RoleViewer))
		mcp.Any("", func(c *gin.Context) {
			// 令牌限定的项目交给 MCP 工具（search、fetch 只看这些项目）
			c.Request = c.Request.WithContext(kbmcp.WithCaller(c.Request.Context(), principalOf(c).Projects))
			h.KB.MCP.ServeHTTP(c.Writer, c.Request)
		})
	}

	api := router.Group("/api/v1", h.authenticate(), h.auditFallback(), h.guardTokenProjects())
	operator := api.Group("", need(access.RoleOperator))
	admin := api.Group("", need(access.RoleAdmin))
	root := api.Group("", needRoot())
	{
		api.GET("/me", h.getMe)
		api.PUT("/me/password", h.changeMyPassword)
		api.POST("/auth/logout", h.logout)
		api.GET("/info", h.getKnowledgeInfo)

		// 项目和库：每个项目一个通用库，每个环境一个环境库。登记在 data_dir/libraries.json（和 Agent 的资源登记同一种格式，
		// 只有项目和环境）。项目、环境的 ID 和 Agent 那边一样时，Agent 在那个环境里自动查对应的库。
		api.GET("/scopes", h.listScopes)
		api.GET("/projects", h.listKBProjects)
		admin.GET("/inventory", h.getInventory)
		admin.PUT("/inventory", h.replaceInventory)
		admin.POST("/inventory/changes", h.changeInventory)

		h.registerKnowledgeRoutes(api, operator, admin)

		// 给程序用的写入接口（SimpleOps Agent 发布故障复盘草稿、开发资料）：和页面上的新建、编辑一样会检测敏感信息、
		// 记版本和操作日志；操作人写调用方传的 X-Operator（Agent 那边的用户名）。
		operator.POST("/knowledge/integration/documents", h.integrationCreateDocument)
		operator.PUT("/knowledge/integration/documents/:id/content", h.guardSyncedDocument, h.integrationSaveContent)
		operator.POST("/knowledge/integration/folders", h.integrationCreateFolder)
		operator.PATCH("/knowledge/integration/folders/:id", h.guardSyncedSubfolder, h.integrationRenameFolder)
		operator.POST("/knowledge/integration/incident-drafts", h.integrationIncidentDraft)

		// 接口令牌（管理员）：给 SimpleOps Agent、别的 Agent 或工具用
		admin.GET("/tokens", h.listAPITokens)
		admin.POST("/tokens", h.createAPIToken)
		admin.DELETE("/tokens/:id", h.revokeAPIToken)
		admin.DELETE("/tokens/:id/record", h.deleteAPIToken)

		root.GET("/users", h.listUsers)
		root.POST("/users", h.createUser)
		root.PATCH("/users/:id", h.updateUser)
		root.PUT("/users/:id/password", h.resetUserPassword)

		admin.GET("/audit-logs", h.listAuditLogs)
		admin.GET("/database", h.getDatabaseInfo)
		// 更换数据库地址（和 Agent 一样）：管理员能看进度和存储位置，测试和切换只有根账号
		admin.GET("/database/switch", h.getDatabaseSwitch)
		dbRoot := api.Group("", needRootTo("只有根账号能更换数据库地址"))
		dbRoot.POST("/database/test", h.testDatabase)
		dbRoot.POST("/database/switch", h.switchDatabase)
		api.GET("/usage", h.getUsage)
		api.GET("/usage/timeline", h.getUsageTimeline)
	}

	serveWeb(router, h.Web)
	return router
}

// getKnowledgeInfo GET /info：知识库平台的名字、版本、对外地址和调用者（Agent 接知识库时用它确认地址和令牌）。
func (h *Handlers) getKnowledgeInfo(c *gin.Context) {
	p := principalOf(c)
	info := gin.H{"product": "simpleops-knowledge", "principal": gin.H{"name": p.Name, "role": p.Role}}
	if h.KB != nil {
		info["version"], info["public_url"] = h.KB.Version, h.KB.PublicURL
	}
	if h.Editor != nil {
		info["inventory_writable"] = h.Editor.Writable() == nil
	}
	// 这个令牌能看到的项目和库（Agent 在“设定 › 知识库”里选项目、按环境选环境库用）
	info["projects"] = h.visibleKBProjects(c)
	if len(p.Projects) > 0 {
		info["principal"] = gin.H{"name": p.Name, "role": p.Role, "projects": p.Projects}
	}
	c.JSON(http.StatusOK, info)
}

// kbProject 是一个项目和它的库。
type kbProject struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	Environments []kbEnvironment `json:"environments"`
}

type kbEnvironment struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Color    string `json:"color,omitempty"`
	Timezone string `json:"timezone"`
}

// listKBProjects GET /projects：项目和它们的环境（没有环境的项目也列出来，它有通用库）。限定了项目的令牌只看到那几个。
func (h *Handlers) listKBProjects(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"projects": h.visibleKBProjects(c)})
}

// visibleKBProjects 是调用方能看到的项目：每个项目一个通用库，每个环境一个环境库。
func (h *Handlers) visibleKBProjects(c *gin.Context) []kbProject {
	p := principalOf(c)
	projects := h.Inventory.Projects()
	out := make([]kbProject, 0, len(projects))
	for _, project := range projects {
		if !p.AllowsProject(project.ID) {
			continue
		}
		item := kbProject{ID: project.ID, Name: project.Name, Description: project.Description, Environments: []kbEnvironment{}}
		for _, e := range project.Environments {
			item.Environments = append(item.Environments, kbEnvironment{ID: e.ID, Name: e.Name, Color: e.Color, Timezone: e.Timezone})
		}
		out = append(out, item)
	}
	return out
}

// integrationLibrary 检查“放进哪个库”：项目要登记过；环境不为空时要是项目下的环境，为空是项目通用库。
// 和页面上不同，程序写通用库不要求管理员：Agent 那边已经按自己的权限检查过（开发助手的发布、故障的复盘）。
func (h *Handlers) integrationLibrary(c *gin.Context, project, environment string) (rag.Library, bool) {
	environment = strings.TrimSpace(environment)
	if !h.allowProject(c, project) {
		return rag.Library{}, false
	}
	if _, err := h.Inventory.Project(project); err != nil {
		errorJSON(c, http.StatusBadRequest, fmt.Sprintf("知识库平台没有项目 %q：请先在知识库平台“项目和库”里建一个同样 ID 的项目", project))
		return rag.Library{}, false
	}
	if environment != "" {
		if _, err := h.Inventory.Environment(inventory.Scope{ProjectID: project, Environment: environment}); err != nil {
			errorJSON(c, http.StatusBadRequest, fmt.Sprintf("知识库平台的项目 %q 下没有环境 %q：请先在“项目和库”里加上", project, environment))
			return rag.Library{}, false
		}
	}
	return rag.Library{ProjectID: project, Environment: environment}, true
}

// 程序写进来的文档允许的来源（别的来源只能在页面上建）。
var integrationOrigins = map[string]bool{"devwork": true, rag.OriginIncident: true}

type integrationDocumentRequest struct {
	ProjectID   string   `json:"project_id"`
	Environment string   `json:"environment"`
	FolderID    *uint    `json:"folder_id"`
	Title       string   `json:"title"`
	Content     string   `json:"content"`
	Services    []string `json:"services"`
	Owner       string   `json:"owner"`
	ReviewDays  int      `json:"review_days"`
	Note        string   `json:"note"`
	Origin      string   `json:"origin"`
	OriginRef   string   `json:"origin_ref"`
	Draft       bool     `json:"draft"`
	Sensitive   string   `json:"sensitive"`
}

// integrationCreateDocument POST /knowledge/integration/documents
func (h *Handlers) integrationCreateDocument(c *gin.Context) {
	var req integrationDocumentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	lib, ok := h.integrationLibrary(c, req.ProjectID, req.Environment)
	if !ok {
		return
	}
	origin := req.Origin
	if origin == "" {
		origin = rag.OriginEditor
	} else if !integrationOrigins[origin] {
		errorJSON(c, http.StatusBadRequest, fmt.Sprintf("origin %q 不对：程序只能写 devwork（开发资料）或 incident（故障复盘）", origin))
		return
	}
	if h.rejectSyncedTarget(c, req.FolderID) {
		return
	}
	res, err := h.Knowledge.CreateDocument(c.Request.Context(), rag.DocumentInput{
		ProjectID: lib.ProjectID, Environment: lib.Environment, FolderID: req.FolderID, Title: req.Title, Content: req.Content,
		Services: req.Services, Owner: req.Owner, ReviewDays: req.ReviewDays, Note: req.Note,
		Origin: origin, OriginRef: req.OriginRef, Draft: req.Draft, Sensitive: req.Sensitive, By: actorOf(c),
	})
	if err != nil {
		knowledgeError(c, err)
		return
	}
	h.audit(c, "knowledge.document.create", "kb_document", strconv.Itoa(int(res.Document.ID)),
		"在"+rag.LibraryLabel(lib.Environment)+"新建文档《"+res.Document.Title+"》（"+principalOf(c).Name+"）",
		gin.H{"sensitive": res.Sensitive, "environment": lib.Environment, "origin": origin, "origin_ref": req.OriginRef})
	c.JSON(http.StatusCreated, res)
}

// integrationSaveContent PUT /knowledge/integration/documents/:id/content
func (h *Handlers) integrationSaveContent(c *gin.Context) {
	h.saveKBContent(c)
}

// integrationCreateFolder POST /knowledge/integration/folders {project_id, environment, parent_id, name}
func (h *Handlers) integrationCreateFolder(c *gin.Context) {
	var req kbFolderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	lib, ok := h.integrationLibrary(c, req.ProjectID, req.Environment)
	if !ok {
		return
	}
	if h.rejectSyncedTarget(c, req.ParentID) {
		return
	}
	folder, err := h.Knowledge.CreateFolder(c.Request.Context(), lib, req.ParentID, req.Name, actorOf(c))
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, folder)
}

// integrationRenameFolder PATCH /knowledge/integration/folders/:id {name}
func (h *Handlers) integrationRenameFolder(c *gin.Context) {
	h.renameKBFolder(c)
}

// integrationIncidentDraft POST /knowledge/integration/incident-drafts：故障解决时写复盘草稿，放进故障所在环境的环境库。
func (h *Handlers) integrationIncidentDraft(c *gin.Context) {
	var req struct {
		ProjectID   string `json:"project_id"`
		Environment string `json:"environment"`
		Title       string `json:"title"`
		Content     string `json:"content"`
		OriginRef   string `json:"origin_ref"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	if strings.TrimSpace(req.Environment) == "" {
		errorJSON(c, http.StatusBadRequest, "复盘草稿要放进故障所在环境的环境库：environment 不能为空")
		return
	}
	lib, ok := h.integrationLibrary(c, req.ProjectID, req.Environment)
	if !ok {
		return
	}
	id, err := h.Knowledge.CreateIncidentDraft(c.Request.Context(), lib.ProjectID, lib.Environment, req.Title, req.Content, req.OriginRef, actorOf(c))
	if err != nil {
		knowledgeError(c, err)
		return
	}
	h.audit(c, "knowledge.document.create", "kb_document", strconv.Itoa(int(id)),
		"故障解决时写进复盘草稿《"+req.Title+"》", gin.H{"environment": lib.Environment, "origin_ref": req.OriginRef})
	c.JSON(http.StatusCreated, gin.H{"document_id": id})
}

// ---- 接口令牌 ----

// listAPITokens GET /tokens
func (h *Handlers) listAPITokens(c *gin.Context) {
	if !h.accessReady(c) {
		return
	}
	list, err := h.Access.ListAPITokens(c.Request.Context())
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"tokens": list})
}

// createAPIToken POST /tokens {name, role}：令牌原文只在这次回答里出现。
func (h *Handlers) createAPIToken(c *gin.Context) {
	if !h.accessReady(c) {
		return
	}
	var req struct {
		Name     string      `json:"name"`
		Role     access.Role `json:"role"`
		Projects []string    `json:"projects"` // 只允许这些项目（可选，空 = 不限）
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	for _, id := range req.Projects {
		if _, err := h.Inventory.Project(strings.TrimSpace(id)); err != nil && strings.TrimSpace(id) != "" {
			errorJSON(c, http.StatusBadRequest, fmt.Sprintf("没有项目 %q", id))
			return
		}
	}
	created, err := h.Access.CreateAPIToken(c.Request.Context(), req.Name, req.Role, req.Projects, actorOf(c))
	if err != nil {
		if errors.Is(err, access.ErrInvalid) {
			errorJSON(c, http.StatusBadRequest, err.Error())
			return
		}
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	scope := "所有项目"
	if len(created.Token.Projects) > 0 {
		scope = "只允许项目 " + strings.Join(created.Token.Projects, "、")
	}
	h.audit(c, "token.create", "access_token", strconv.Itoa(int(created.Token.ID)),
		fmt.Sprintf("新建接口令牌「%s」（%s，%s）", created.Token.Name, created.Token.Role.Label(), scope), gin.H{"projects": created.Token.Projects})
	c.JSON(http.StatusCreated, created)
}

// deleteAPIToken DELETE /tokens/:id/record：删掉一个已作废的令牌记录（还能用的要先作废）。
func (h *Handlers) deleteAPIToken(c *gin.Context) {
	if !h.accessReady(c) {
		return
	}
	id, ok := idParam(c)
	if !ok {
		return
	}
	t, err := h.Access.DeleteAPIToken(c.Request.Context(), id)
	switch {
	case errors.Is(err, access.ErrTokenNotFound):
		errorJSON(c, http.StatusNotFound, err.Error())
		return
	case errors.Is(err, access.ErrTokenActive):
		errorJSON(c, http.StatusConflict, err.Error())
		return
	case err != nil:
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	h.audit(c, "token.delete", "access_token", strconv.Itoa(int(id)), fmt.Sprintf("删除已作废的接口令牌「%s」", t.Name), nil)
	c.Status(http.StatusNoContent)
}

// revokeAPIToken DELETE /tokens/:id：作废，立即不能用。
func (h *Handlers) revokeAPIToken(c *gin.Context) {
	if !h.accessReady(c) {
		return
	}
	id, ok := idParam(c)
	if !ok {
		return
	}
	t, err := h.Access.RevokeAPIToken(c.Request.Context(), id)
	if errors.Is(err, access.ErrTokenNotFound) {
		errorJSON(c, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	h.audit(c, "token.revoke", "access_token", strconv.Itoa(int(id)), fmt.Sprintf("作废接口令牌「%s」", t.Name), nil)
	c.JSON(http.StatusOK, t)
}
