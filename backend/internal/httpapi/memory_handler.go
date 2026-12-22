package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/usermemory"
)

// 本文件是个人记忆的接口（docs/design/32-个人记忆.md）。规矩：
//
//   - 记忆按人隔离：每个登录的账号（只读角色也能提问，所以也有记忆）只能看、改自己的记忆；
//   - 严格互不可见：管理员也看不到别人的记忆内容和整理日志，只能看谁有几条、按环境打开关掉记忆；
//   - 安装令牌、本机开发不是账号，没有记忆（返回 400）；
//   - 改记忆不改变任何权限：这里只读写 SimpleOps 自己的数据。
//
// 对话里的三个操作（纠正、撤销小字提示里记下的、看一次会话压缩）挂在会话下面，权限跟着会话走（chat/actor.go）。

// registerMemoryRoutes 注册个人记忆的路由。
func (h *Handlers) registerMemoryRoutes(api, admin *gin.RouterGroup) {
	api.GET("/memories", h.listMemories)
	api.POST("/memories", h.createMemory)
	api.GET("/memories/:id", h.getMemory)
	api.PATCH("/memories/:id", h.updateMemory)
	api.POST("/memories/:id/adopt", h.adoptMemory)
	api.POST("/memories/:id/wrong", h.markMemoryWrong)
	api.DELETE("/memories/:id", h.deleteMemory)
	api.GET("/memories/runs", h.listMemoryRuns)
	api.GET("/memories/runs/:id", h.getMemoryRun)
	api.POST("/memories/runs", h.startMemoryRun) // 立即整理自己的记忆
	admin.GET("/memories/owners", h.listMemoryOwners)
	admin.PUT("/memories/settings", h.putMemorySettings)

	api.POST("/conversations/:id/messages/:mid/corrections", h.correctMessage)
	api.POST("/conversations/:id/messages/:mid/activities/:aid/undo", h.undoMemoryActivity)
	api.GET("/conversations/:id/folds/:fid", h.getMemoryFold)
}

// memoryOwner 返回这次请求的记忆空间：永远是自己的。个人记忆严格互不可见：
// 管理员也看不到别人的记忆内容和整理日志，只能看谁有几条（listMemoryOwners）、按环境开关。
// 带 owner_id 查别人的一律拒绝。不是账号时返回 false（已经写好错误）。
func (h *Handlers) memoryOwner(c *gin.Context) (usermemory.Space, bool) {
	p := principalOf(c)
	scope, ok := scopeFromQuery(c)
	if !ok {
		return usermemory.Space{}, false
	}
	if _, err := h.Inventory.Environment(scope); err != nil {
		errorJSON(c, http.StatusNotFound, err.Error())
		return usermemory.Space{}, false
	}
	if p.UserID == 0 {
		errorJSON(c, http.StatusBadRequest, usermemory.ErrNoOwner.Error())
		return usermemory.Space{}, false
	}
	if raw := c.Query("owner_id"); raw != "" {
		if id, err := strconv.ParseUint(raw, 10, 64); err != nil || uint(id) != p.UserID {
			errorJSON(c, http.StatusForbidden, "个人记忆只有本人能看，管理员也看不到别人的记忆")
			return usermemory.Space{}, false
		}
	}
	return usermemory.Space{Scope: scope, OwnerID: p.UserID, OwnerName: p.Name}, true
}

// memoryError 把个人记忆的错误转成 HTTP 状态。
func memoryError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, usermemory.ErrNotFound), errors.Is(err, chat.ErrMessageNotFound), errors.Is(err, chat.ErrFoldNotFound):
		errorJSON(c, http.StatusNotFound, err.Error())
	case errors.Is(err, usermemory.ErrRunning):
		errorJSON(c, http.StatusConflict, err.Error())
	case errors.Is(err, usermemory.ErrRejected), errors.Is(err, usermemory.ErrNoOwner), errors.Is(err, usermemory.ErrDisabled),
		errors.Is(err, chat.ErrMemoryOff), errors.Is(err, chat.ErrNotPersonal):
		errorJSON(c, http.StatusBadRequest, err.Error())
	default:
		chatError(c, err)
	}
}

// listMemories 列出自己在一个环境的记忆和这个环境的开关。GET /api/v1/memories?project_id=&environment=&status=&q=
func (h *Handlers) listMemories(c *gin.Context) {
	sp, ok := h.memoryOwner(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	var statuses []string
	if s := strings.TrimSpace(c.Query("status")); s != "" {
		statuses = strings.Split(s, ",")
	}
	list, err := h.UserMemory.List(ctx, usermemory.Filter{Space: sp, Statuses: statuses, Query: c.Query("q"), Limit: 500})
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	settings, err := h.UserMemory.Settings(ctx, sp.Scope)
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	if list == nil {
		list = []usermemory.Memory{}
	}
	c.JSON(http.StatusOK, gin.H{
		"memories": list, "settings": settings,
		"limits": gin.H{"max_per_env": h.UserMemory.Config().MaxPerEnv, "max_runes": usermemory.MaxContentRunes},
	})
}

// createMemoryRequest 是自己在记忆页上写一条。偏好、习惯对所有环境都有用（存成项目通用）；common 为 true 时别的类型也存成通用。
type createMemoryRequest struct {
	Kind    string `json:"kind"`
	Content string `json:"content"`
	Common  bool   `json:"common"`
}

// createMemory 自己写一条记忆（立刻生效）。POST /api/v1/memories?project_id=&environment=
func (h *Handlers) createMemory(c *gin.Context) {
	sp, ok := h.memoryOwner(c)
	if !ok {
		return
	}
	var req createMemoryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	res, err := h.UserMemory.Write(c.Request.Context(), usermemory.NewMemory{
		Space: sp, Common: req.Common, Kind: req.Kind, Content: req.Content,
		Author: usermemory.AuthorHuman, AuthorName: sp.OwnerName, Source: usermemory.Source{Kind: usermemory.SourceManual},
	})
	if err != nil {
		memoryError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

// memoryID 读路径里的记忆编号，和 project_id 一起（记忆必须是这个项目的）。
func memoryID(c *gin.Context) (string, uint, bool) {
	id, ok := idParam(c)
	if !ok {
		return "", 0, false
	}
	project := c.Query("project_id")
	if project == "" {
		errorJSON(c, http.StatusBadRequest, "需要查询参数 project_id")
		return "", 0, false
	}
	if principalOf(c).UserID == 0 {
		errorJSON(c, http.StatusBadRequest, usermemory.ErrNoOwner.Error())
		return "", 0, false
	}
	return project, id, true
}

// getMemory 取自己的一条记忆（右侧“记忆”页签点开小字提示时用）；别人的和不存在一样（404），管理员也一样。
// GET /api/v1/memories/:id?project_id=
func (h *Handlers) getMemory(c *gin.Context) {
	project, id, ok := memoryID(c)
	if !ok {
		return
	}
	m, err := h.UserMemory.Get(c.Request.Context(), project, id)
	if err != nil {
		memoryError(c, err)
		return
	}
	if m.OwnerID != principalOf(c).UserID {
		errorJSON(c, http.StatusNotFound, usermemory.ErrNotFound.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"memory": m})
}

// updateMemoryRequest 是改一条记忆：内容、类型、固定，都可选。
type updateMemoryRequest struct {
	Content *string `json:"content"`
	Kind    *string `json:"kind"`
	Pinned  *bool   `json:"pinned"`
}

// updateMemory 改自己的一条记忆。PATCH /api/v1/memories/:id?project_id=
func (h *Handlers) updateMemory(c *gin.Context) {
	project, id, ok := memoryID(c)
	if !ok {
		return
	}
	var req updateMemoryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	p := principalOf(c)
	m, err := h.UserMemory.Update(c.Request.Context(), project, p.UserID, id,
		usermemory.Edit{Content: req.Content, Kind: req.Kind, Pinned: req.Pinned}, p.Name)
	if err != nil {
		memoryError(c, err)
		return
	}
	c.JSON(http.StatusOK, m)
}

// adoptMemory 把自己的一条候选转成有效。POST /api/v1/memories/:id/adopt?project_id=
func (h *Handlers) adoptMemory(c *gin.Context) {
	project, id, ok := memoryID(c)
	if !ok {
		return
	}
	p := principalOf(c)
	m, err := h.UserMemory.Adopt(c.Request.Context(), project, p.UserID, id, p.Name)
	if err != nil {
		memoryError(c, err)
		return
	}
	c.JSON(http.StatusOK, m)
}

// markMemoryWrong 自己标“这条不对”：推翻它。POST /api/v1/memories/:id/wrong?project_id=  {"reason": "..."}
func (h *Handlers) markMemoryWrong(c *gin.Context) {
	project, id, ok := memoryID(c)
	if !ok {
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	_ = c.ShouldBindJSON(&req)
	p := principalOf(c)
	m, err := h.UserMemory.MarkWrong(c.Request.Context(), project, p.UserID, id, req.Reason, p.Name)
	if err != nil {
		memoryError(c, err)
		return
	}
	c.JSON(http.StatusOK, m)
}

// deleteMemory 删掉自己的一条记忆（立刻删，整理员不会再记回来）。DELETE /api/v1/memories/:id?project_id=
func (h *Handlers) deleteMemory(c *gin.Context) {
	project, id, ok := memoryID(c)
	if !ok {
		return
	}
	if _, err := h.UserMemory.Delete(c.Request.Context(), project, principalOf(c).UserID, id); err != nil {
		memoryError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// listMemoryRuns 整理日志：自己在一个环境最近的整理。GET /api/v1/memories/runs?project_id=&environment=
func (h *Handlers) listMemoryRuns(c *gin.Context) {
	sp, ok := h.memoryOwner(c)
	if !ok {
		return
	}
	runs, err := h.UserMemory.Runs(c.Request.Context(), sp, 30)
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	if runs == nil {
		runs = []usermemory.Run{}
	}
	c.JSON(http.StatusOK, gin.H{"runs": runs})
}

// getMemoryRun 自己的一次整理的明细；别人的和不存在一样（404），管理员也一样。GET /api/v1/memories/runs/:id?project_id=
func (h *Handlers) getMemoryRun(c *gin.Context) {
	project, id, ok := memoryID(c)
	if !ok {
		return
	}
	run, err := h.UserMemory.GetRun(c.Request.Context(), project, id)
	if err != nil {
		memoryError(c, err)
		return
	}
	if run.OwnerID != principalOf(c).UserID {
		errorJSON(c, http.StatusNotFound, usermemory.ErrNotFound.Error())
		return
	}
	c.JSON(http.StatusOK, run)
}

// startMemoryRun 立即整理自己在这个环境的记忆（在后台跑，结果看整理日志）。POST /api/v1/memories/runs?project_id=&environment=
func (h *Handlers) startMemoryRun(c *gin.Context) {
	sp, ok := h.memoryOwner(c)
	if !ok {
		return
	}
	if h.MemoryConsolidator == nil {
		errorJSON(c, http.StatusBadRequest, "没有可用的整理模型")
		return
	}
	run, err := h.MemoryConsolidator.StartRun(c.Request.Context(), sp, sp.OwnerName)
	if err != nil {
		memoryError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, run)
}

// listMemoryOwners 管理员看这个环境里谁有记忆、各几条（只有人名和条数，看不到内容）。GET /api/v1/memories/owners?project_id=&environment=
func (h *Handlers) listMemoryOwners(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok {
		return
	}
	owners, err := h.UserMemory.Owners(c.Request.Context(), scope)
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	if owners == nil {
		owners = []usermemory.Owner{}
	}
	c.JSON(http.StatusOK, gin.H{"owners": owners})
}

// putMemorySettings 管理员打开、关掉一个环境的个人记忆。PUT /api/v1/memories/settings?project_id=&environment=  {"enabled": true}
// 关掉以后对话不用也不写记忆、不整理，已有的记忆不删。
func (h *Handlers) putMemorySettings(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok {
		return
	}
	if _, err := h.Inventory.Environment(scope); err != nil {
		errorJSON(c, http.StatusNotFound, err.Error())
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Enabled == nil {
		errorJSON(c, http.StatusBadRequest, "需要 enabled")
		return
	}
	ctx := c.Request.Context()
	if err := h.UserMemory.SetEnabled(ctx, scope, *req.Enabled, actorOf(c)); err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	settings, err := h.UserMemory.Settings(ctx, scope)
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, settings)
}

// conversationMessage 读路径里的会话编号和消息编号。
func conversationMessage(c *gin.Context) (uint, uint, bool) {
	id, ok := idParam(c)
	if !ok {
		return 0, 0, false
	}
	mid, err := strconv.ParseUint(c.Param("mid"), 10, 64)
	if err != nil || mid == 0 {
		errorJSON(c, http.StatusBadRequest, "消息 ID 必须是正整数")
		return 0, 0, false
	}
	return id, uint(mid), true
}

// correctMessage 答复下面的“纠正”：记成自己的个人记忆，立刻生效。POST /api/v1/conversations/:id/messages/:mid/corrections  {"content": "..."}
func (h *Handlers) correctMessage(c *gin.Context) {
	id, mid, ok := conversationMessage(c)
	if !ok {
		return
	}
	var req struct {
		Content string `json:"content"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	m, activity, err := h.Chat.CorrectMessage(c.Request.Context(), chatActor(c), id, mid, req.Content)
	if err != nil {
		memoryError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"memory": m, "activity": activity})
}

// undoMemoryActivity 撤销答复上小字提示里记下的记忆。POST /api/v1/conversations/:id/messages/:mid/activities/:aid/undo
func (h *Handlers) undoMemoryActivity(c *gin.Context) {
	id, mid, ok := conversationMessage(c)
	if !ok {
		return
	}
	a, err := h.Chat.UndoMemoryWrite(c.Request.Context(), chatActor(c), id, mid, c.Param("aid"))
	if err != nil {
		memoryError(c, err)
		return
	}
	c.JSON(http.StatusOK, a)
}

// getMemoryFold 一次会话压缩的详情（摘要、压缩前后的 token）。GET /api/v1/conversations/:id/folds/:fid
func (h *Handlers) getMemoryFold(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	fid, err := strconv.ParseUint(c.Param("fid"), 10, 64)
	if err != nil || fid == 0 {
		errorJSON(c, http.StatusBadRequest, "压缩记录 ID 必须是正整数")
		return
	}
	f, err := h.Chat.GetFold(c.Request.Context(), chatActor(c), id, uint(fid))
	if err != nil {
		memoryError(c, err)
		return
	}
	c.JSON(http.StatusOK, f)
}
