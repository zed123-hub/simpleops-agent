package httpapi

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/incident"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/task"
)

// 本文件是两组接口：外部 job 推送入口（task-hooks）和维护静默（silences）。
//
//	推送：POST /api/v1/task-hooks/:project/:env/:hook   不用登录，校验入口自己的令牌（和告警来源一样）
//	入口：GET（运维，建事件任务时选）/ POST、DELETE（管理员：令牌等于开了一个对外的口子）
//	静默：GET（所有人）/ POST、取消（运维）

// receiveTaskHook 收外部 job 推送的结果，交给条件符合的事件任务。
// 入口不存在和令牌不对返回同一个错误，不让人试出有哪些入口。
func (h *Handlers) receiveTaskHook(c *gin.Context) {
	scope := inventory.Scope{ProjectID: c.Param("project"), Environment: c.Param("env")}
	token := ""
	if auth := c.GetHeader("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		token = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	} else if _, password, ok := c.Request.BasicAuth(); ok {
		token = password
	}
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, task.MaxHookPayload+1))
	if err != nil {
		errorJSON(c, http.StatusBadRequest, "读取请求失败")
		return
	}
	if len(body) > task.MaxHookPayload {
		errorJSON(c, http.StatusRequestEntityTooLarge, "请求太大（上限 64 KB）")
		return
	}
	hook, queued, skipped, err := h.Tasks.ReceiveHook(c.Request.Context(), scope, c.Param("hook"), token, body)
	switch {
	case errors.Is(err, task.ErrNotFound), errors.Is(err, task.ErrHookAuth):
		errorJSON(c, http.StatusUnauthorized, "推送入口不存在或令牌无效")
		return
	case errors.Is(err, task.ErrInvalid):
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	log.Printf("推送入口 %s：收到推送，排上队 %d 个事件任务，没执行 %d 个", scope.ResourceRef(hook.HookID), queued, skipped)
	c.JSON(http.StatusAccepted, gin.H{"queued": queued, "skipped": skipped})
}

// listTaskHooks 列出环境的推送入口（不含令牌）。GET /task-hooks?project_id=&environment=
func (h *Handlers) listTaskHooks(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok {
		return
	}
	list, err := h.Tasks.ListHooks(c.Request.Context(), scope)
	if err != nil {
		taskError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"hooks": list})
}

type createHookRequest struct {
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	HookID      string `json:"hook_id"`
	Name        string `json:"name"`
}

// createTaskHook 新建推送入口（管理员）。令牌只在这次返回里出现，之后看不到。POST /task-hooks
func (h *Handlers) createTaskHook(c *gin.Context) {
	var req createHookRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	scope := inventory.Scope{ProjectID: req.ProjectID, Environment: req.Environment}
	hook, token, err := h.Tasks.CreateHook(c.Request.Context(), scope, req.HookID, req.Name, actorOf(c))
	if err != nil {
		taskError(c, err)
		return
	}
	// 操作日志只记入口，不记令牌。
	h.audit(c, "task_hook.create", "task_hook", strconv.Itoa(int(hook.ID)),
		fmt.Sprintf("新建推送入口 %s「%s」（%s / %s）", hook.HookID, hook.Name, hook.ProjectID, hook.Environment), nil)
	c.JSON(http.StatusCreated, gin.H{
		"hook": hook, "token": token,
		"path": fmt.Sprintf("/api/v1/task-hooks/%s/%s/%s", hook.ProjectID, hook.Environment, hook.HookID),
	})
}

// deleteTaskHook 删除推送入口（管理员）。还有事件任务用它时不能删。DELETE /task-hooks/:id
func (h *Handlers) deleteTaskHook(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	hook, err := h.Tasks.DeleteHook(c.Request.Context(), id)
	if err != nil {
		taskError(c, err)
		return
	}
	h.audit(c, "task_hook.delete", "task_hook", strconv.Itoa(int(id)),
		fmt.Sprintf("删除推送入口 %s「%s」（%s / %s）", hook.HookID, hook.Name, hook.ProjectID, hook.Environment), nil)
	c.Status(http.StatusNoContent)
}

// silenceError 把静默的错误换成 HTTP 状态码。
func silenceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, incident.ErrNotFound):
		errorJSON(c, http.StatusNotFound, err.Error())
	case errors.Is(err, incident.ErrSilence):
		errorJSON(c, http.StatusBadRequest, err.Error())
	default:
		errorJSON(c, http.StatusInternalServerError, err.Error())
	}
}

// listSilences 列出环境的维护静默。GET /silences?project_id=&environment=
func (h *Handlers) listSilences(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok {
		return
	}
	list, err := h.Incidents.ListSilences(c.Request.Context(), scope)
	if err != nil {
		silenceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"silences": list})
}

type createSilenceRequest struct {
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	incident.SilenceInput
}

// createSilence 新建维护静默（运维）。POST /silences
func (h *Handlers) createSilence(c *gin.Context) {
	var req createSilenceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	scope := inventory.Scope{ProjectID: req.ProjectID, Environment: req.Environment}
	sl, err := h.Incidents.CreateSilence(c.Request.Context(), scope, req.SilenceInput, actorOf(c))
	if err != nil {
		silenceError(c, err)
		return
	}
	h.audit(c, "silence.create", "silence", strconv.Itoa(int(sl.ID)),
		fmt.Sprintf("新建维护静默 #%d（%s / %s，到 %s）：%s", sl.ID, sl.ProjectID, sl.Environment,
			sl.EndsAt.Format("2006-01-02 15:04 MST"), sl.Reason), gin.H{"matchers": sl.Matchers})
	c.JSON(http.StatusCreated, sl)
}

// cancelSilence 提前结束维护静默（运维）。POST /silences/:id/cancel
func (h *Handlers) cancelSilence(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	sl, err := h.Incidents.CancelSilence(c.Request.Context(), id, actorOf(c))
	if err != nil {
		silenceError(c, err)
		return
	}
	h.audit(c, "silence.cancel", "silence", strconv.Itoa(int(sl.ID)),
		fmt.Sprintf("提前结束维护静默 #%d（%s / %s）：%s", sl.ID, sl.ProjectID, sl.Environment, sl.Reason), nil)
	c.JSON(http.StatusOK, sl)
}
