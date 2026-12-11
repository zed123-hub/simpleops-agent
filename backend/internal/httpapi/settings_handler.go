package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/capability"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/skill"
)

// 本文件是“设定”页面的接口：工具开关、技能，以及文件夹和会话上的技能设置。
// 模型设置在 model_handler.go，登录和用户管理在 access_handler.go。

// ---------- 工具开关 ----------

// listCapabilities 返回一个项目环境的工具清单和开关。
// GET /api/v1/capabilities?project_id=demo&environment=dev[&probe=1]
// probe=1 时会连接每个 MCP 服务，检查能不能连上、取回工具说明。
func (h *Handlers) listCapabilities(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok {
		return
	}
	var lister capability.ToolLister
	if h.MCP != nil {
		lister = h.MCP
	}
	overview, err := h.Capabilities.Overview(c.Request.Context(), scope, lister, c.Query("probe") == "1")
	if err != nil {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	c.JSON(http.StatusOK, overview)
}

// capabilityRequest 是一次开关操作。
type capabilityRequest struct {
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	capability.Change
}

// setCapability 打开或关闭一项工具，返回最新的工具清单。PUT /api/v1/capabilities
func (h *Handlers) setCapability(c *gin.Context) {
	var req capabilityRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.ProjectID == "" || req.Environment == "" {
		errorJSON(c, http.StatusBadRequest, "需要 project_id、environment、kind、target 和 enabled")
		return
	}
	scope := inventory.Scope{ProjectID: req.ProjectID, Environment: req.Environment}
	req.Change.Operator = operatorFrom(c, req.Change.Operator)
	if err := h.Capabilities.Apply(c.Request.Context(), scope, req.Change); err != nil {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	overview, err := h.Capabilities.Overview(c.Request.Context(), scope, nil, false)
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, overview)
}

// ---------- 技能 ----------

// listSkills 列出全部技能。GET /api/v1/skills
func (h *Handlers) listSkills(c *gin.Context) {
	list, err := h.Skills.List(c.Request.Context())
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"skills": list})
}

// createSkill 新建技能。POST /api/v1/skills
func (h *Handlers) createSkill(c *gin.Context) {
	var in skill.Input
	if err := c.ShouldBindJSON(&in); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	in.Operator = operatorFrom(c, in.Operator)
	sk, err := h.Skills.Create(c.Request.Context(), in)
	if err != nil {
		skillError(c, err)
		return
	}
	c.JSON(http.StatusCreated, sk)
}

// updateSkill 修改技能（名字、适用场景、正文、开关）。PUT /api/v1/skills/:id
func (h *Handlers) updateSkill(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var in skill.Input
	if err := c.ShouldBindJSON(&in); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	in.Operator = operatorFrom(c, in.Operator)
	sk, err := h.Skills.Update(c.Request.Context(), id, in)
	if err != nil {
		skillError(c, err)
		return
	}
	c.JSON(http.StatusOK, sk)
}

// skillSwitchRequest 是只改技能开关的请求体。
type skillSwitchRequest struct {
	Enabled  *bool  `json:"enabled"`
	Operator string `json:"operator"`
}

// switchSkill 启用或停用技能（全局开关）。PATCH /api/v1/skills/:id
func (h *Handlers) switchSkill(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req skillSwitchRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.Enabled == nil {
		errorJSON(c, http.StatusBadRequest, "需要 enabled")
		return
	}
	sk, err := h.Skills.SetEnabled(c.Request.Context(), id, *req.Enabled, operatorFrom(c, req.Operator))
	if err != nil {
		skillError(c, err)
		return
	}
	c.JSON(http.StatusOK, sk)
}

// deleteSkill 删除技能。DELETE /api/v1/skills/:id
func (h *Handlers) deleteSkill(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	if err := h.Skills.Delete(c.Request.Context(), id); err != nil {
		skillError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// ---------- 文件夹默认技能 ----------

// folderSkillsBody 是文件夹默认技能的请求和返回格式。
type folderSkillsBody struct {
	SkillIDs []uint `json:"skill_ids"`
}

// getFolderSkills 返回文件夹的默认技能。GET /api/v1/folders/:id/skills
func (h *Handlers) getFolderSkills(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	if _, err := h.Chat.GetFolder(c.Request.Context(), chatActor(c), id); err != nil {
		chatError(c, err)
		return
	}
	ids, err := h.Skills.FolderSkillIDs(c.Request.Context(), id)
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, folderSkillsBody{SkillIDs: ids})
}

// putFolderSkills 设置文件夹的默认技能（整体替换）。PUT /api/v1/folders/:id/skills
func (h *Handlers) putFolderSkills(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req folderSkillsBody
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "需要 skill_ids")
		return
	}
	if _, err := h.Chat.GetFolder(c.Request.Context(), chatActor(c), id); err != nil {
		chatError(c, err)
		return
	}
	if err := h.Skills.SetFolderSkills(c.Request.Context(), id, req.SkillIDs); err != nil {
		skillError(c, err)
		return
	}
	h.getFolderSkills(c)
}

// ---------- 会话上的技能 ----------

// getConversationSkills 返回全部技能在这个会话里的状态。GET /api/v1/conversations/:id/skills
func (h *Handlers) getConversationSkills(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	if err := h.Chat.CheckAccess(c.Request.Context(), chatActor(c), id); err != nil {
		chatError(c, err)
		return
	}
	target, err := h.Chat.SkillTarget(c.Request.Context(), id)
	if err != nil {
		chatError(c, err)
		return
	}
	views, err := h.Skills.ConversationView(c.Request.Context(), target)
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	var folder gin.H
	if target.FolderID != nil {
		folder = gin.H{"id": *target.FolderID, "name": target.FolderName}
	}
	c.JSON(http.StatusOK, gin.H{"folder": folder, "skills": views})
}

// conversationSkillRequest 是会话上一个技能的设置。
type conversationSkillRequest struct {
	Mode string `json:"mode"` // include / exclude / inherit
}

// putConversationSkill 在会话里指定、排除某个技能，或恢复跟随。
// PUT /api/v1/conversations/:id/skills/:skillId
func (h *Handlers) putConversationSkill(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	skillID, err := strconv.ParseUint(c.Param("skillId"), 10, 64)
	if err != nil || skillID == 0 {
		errorJSON(c, http.StatusBadRequest, "技能 ID 必须是正整数")
		return
	}
	var req conversationSkillRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "需要 mode")
		return
	}
	if err := h.Chat.CheckAccess(c.Request.Context(), chatActor(c), id); err != nil {
		chatError(c, err)
		return
	}
	if err := h.Skills.SetConversationMode(c.Request.Context(), id, uint(skillID), req.Mode); err != nil {
		skillError(c, err)
		return
	}
	h.getConversationSkills(c)
}

// skillError 把技能服务的错误转成合适的 HTTP 状态码。
func skillError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, skill.ErrNotFound):
		errorJSON(c, http.StatusNotFound, err.Error())
	case errors.Is(err, skill.ErrInvalid):
		errorJSON(c, http.StatusBadRequest, err.Error())
	default:
		errorJSON(c, http.StatusInternalServerError, err.Error())
	}
}
