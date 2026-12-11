package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/task"
)

// 本文件是“任务”的接口（docs/design/23-任务.md）。看：所有人；建、改、删、启停、试跑、立即运行：运维及以上。
// 事件触发的推送入口和维护静默见 event_task_handler.go。
// 每次运行的过程在它的运行会话里（和故障调查会话一样全队共享），用会话接口读取和追问。

// taskError 把任务服务的错误换成 HTTP 状态码。
func taskError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, task.ErrNotFound):
		errorJSON(c, http.StatusNotFound, err.Error())
	case errors.Is(err, task.ErrBusy):
		errorJSON(c, http.StatusConflict, err.Error())
	case errors.Is(err, task.ErrInvalid), errors.Is(err, task.ErrState), errors.Is(err, task.ErrSchedule), errors.Is(err, task.ErrDraft):
		errorJSON(c, http.StatusBadRequest, err.Error())
	default:
		errorJSON(c, http.StatusInternalServerError, err.Error())
	}
}

// listTasks 列出一个项目环境的任务和默认上限。GET /tasks?project_id=&environment=
func (h *Handlers) listTasks(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok {
		return
	}
	items, err := h.Tasks.List(c.Request.Context(), scope)
	if err != nil {
		taskError(c, err)
		return
	}
	d := h.Tasks.DefaultLimits()
	c.JSON(http.StatusOK, gin.H{"tasks": items, "defaults": gin.H{
		"max_iterations": d.MaxIterations, "max_tokens": d.MaxTokens, "timeout_minutes": d.TimeoutMinutes, "daily_limit": 20,
	}, "event_kinds": task.EventKinds})
}

// getTask 返回任务和最近的运行。GET /tasks/:id
func (h *Handlers) getTask(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	t, err := h.Tasks.Get(c.Request.Context(), id)
	if err != nil {
		taskError(c, err)
		return
	}
	runs, err := h.Tasks.Runs(c.Request.Context(), id)
	if err != nil {
		taskError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"task": t, "runs": runs})
}

// getTaskRun 返回一次运行（含结论全文）。GET /tasks/:id/runs/:run
func (h *Handlers) getTaskRun(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	runID, err := strconv.ParseUint(c.Param("run"), 10, 64)
	if err != nil || runID == 0 {
		errorJSON(c, http.StatusBadRequest, "运行编号必须是正整数")
		return
	}
	run, err := h.Tasks.GetRun(c.Request.Context(), uint(runID))
	if err != nil || run.TaskID != id {
		errorJSON(c, http.StatusNotFound, "运行记录不存在")
		return
	}
	c.JSON(http.StatusOK, run)
}

type createTaskRequest struct {
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	task.Input
}

// createTask 新建任务（运维）。一次性任务选了“立即”的同时开始运行，返回里带这次运行。POST /tasks
func (h *Handlers) createTask(c *gin.Context) {
	var req createTaskRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	scope := inventory.Scope{ProjectID: req.ProjectID, Environment: req.Environment}
	t, run, err := h.Tasks.Create(c.Request.Context(), scope, req.Input, actorOf(c))
	if err != nil && t == nil {
		taskError(c, err)
		return
	}
	h.audit(c, "task.create", "task", strconv.Itoa(int(t.ID)), fmt.Sprintf("新建任务 #%d「%s」（%s）", t.ID, t.Name, triggerText(t)), nil)
	resp := gin.H{"task": t, "run": run}
	if err != nil {
		resp["warning"] = err.Error() // 任务建好了，但马上运行没排上队
	}
	c.JSON(http.StatusCreated, resp)
}

// updateTask 修改任务（运维）。PUT /tasks/:id
func (h *Handlers) updateTask(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var in task.Input
	if err := c.ShouldBindJSON(&in); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	before, err := h.Tasks.Get(c.Request.Context(), id)
	if err != nil {
		taskError(c, err)
		return
	}
	t, err := h.Tasks.Update(c.Request.Context(), id, in, actorOf(c))
	if err != nil {
		taskError(c, err)
		return
	}
	summary := fmt.Sprintf("修改任务 #%d「%s」", t.ID, t.Name)
	if before.Status != t.Status && t.Status == task.StatusTrial {
		summary += "（改了要做的事或上限，回到待试跑）"
	}
	h.audit(c, "task.update", "task", strconv.Itoa(int(t.ID)), summary, nil)
	c.JSON(http.StatusOK, t)
}

// deleteTask 删除任务和它的运行记录（运维）。DELETE /tasks/:id
func (h *Handlers) deleteTask(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	t, err := h.Tasks.Delete(c.Request.Context(), id)
	if err != nil {
		taskError(c, err)
		return
	}
	h.audit(c, "task.delete", "task", strconv.Itoa(int(t.ID)), fmt.Sprintf("删除任务 #%d「%s」", t.ID, t.Name), nil)
	c.Status(http.StatusNoContent)
}

// taskAction 是试跑、立即运行、启用、暂停这几个按钮的接口（运维）。POST /tasks/:id/<action>
func (h *Handlers) taskAction(action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := idParam(c)
		if !ok {
			return
		}
		ctx, by := c.Request.Context(), actorOf(c)
		var (
			t   *task.Task
			run *task.Run
			err error
		)
		switch action {
		case "trial":
			run, err = h.Tasks.Trial(ctx, id, by)
		case "run":
			run, err = h.Tasks.RunNow(ctx, id, by)
		case "enable":
			t, err = h.Tasks.Enable(ctx, id, by)
		case "pause":
			t, err = h.Tasks.Pause(ctx, id, by)
		}
		if err != nil {
			taskError(c, err)
			return
		}
		if t == nil {
			t, _ = h.Tasks.Get(ctx, id)
		}
		what := map[string]string{"trial": "试跑", "run": "立即运行", "enable": "启用", "pause": "暂停"}[action]
		name := ""
		if t != nil {
			name = t.Name
		}
		h.audit(c, "task."+action, "task", strconv.Itoa(int(id)), fmt.Sprintf("%s任务 #%d「%s」", what, id, name), nil)
		c.JSON(http.StatusOK, gin.H{"task": t, "run": run})
	}
}

type schedulePreviewRequest struct {
	ProjectID   string        `json:"project_id"`
	Environment string        `json:"environment"`
	Schedule    task.Schedule `json:"schedule"`
}

// previewSchedule 返回定时规则的人话说法和接下来 3 次运行时间。POST /tasks/schedule-preview
func (h *Handlers) previewSchedule(c *gin.Context) {
	var req schedulePreviewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	text, next, err := h.Tasks.Preview(inventory.Scope{ProjectID: req.ProjectID, Environment: req.Environment}, req.Schedule, 3)
	if err != nil {
		taskError(c, err)
		return
	}
	if next == nil {
		next = []time.Time{}
	}
	c.JSON(http.StatusOK, gin.H{"text": text, "next": next, "schedule": req.Schedule})
}

type taskDraftRequest struct {
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	Text        string `json:"text"`
}

// draftTask 把一句话填成任务草稿，不保存（运维）。POST /tasks/draft
func (h *Handlers) draftTask(c *gin.Context) {
	var req taskDraftRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	d, err := h.Tasks.Draft(c.Request.Context(), inventory.Scope{ProjectID: req.ProjectID, Environment: req.Environment}, req.Text)
	if err != nil {
		taskError(c, err)
		return
	}
	c.JSON(http.StatusOK, d)
}

// triggerText 是操作日志里的触发方式。
func triggerText(t *task.Task) string {
	switch {
	case t.TriggerKind == task.TriggerSchedule && t.Schedule != nil:
		return "定时：" + t.Schedule.Describe()
	case t.TriggerKind == task.TriggerEvent && t.EventSpec != nil:
		return "事件触发：" + t.EventSpec.Kind
	case t.RunAt != nil:
		return "一次性：" + t.RunAt.Format("2006-01-02 15:04 UTC")
	default:
		return "一次性：立即"
	}
}
