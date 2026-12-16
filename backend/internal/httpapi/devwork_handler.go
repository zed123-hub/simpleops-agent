package httpapi

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/devwork"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/kbapi"
)

// 本文件是“运维开发助手”的接口（docs/design/27-运维开发助手.md）。看：所有人；建、改、删、起草、定稿、合并进开发资料：运维及以上。
// 每次起草的过程在它的起草会话里（和故障调查会话一样全队共享），用会话接口读取。

// registerDevWorkRoutes 注册开发助手的接口（router.go 调用）。
func (h *Handlers) registerDevWorkRoutes(api, operator *gin.RouterGroup) {
	api.GET("/dev-works", h.listDevWorks)
	api.GET("/dev-works/:id", h.getDevWork)
	api.GET("/dev-works/:id/stages/:stage", h.getDevStage)
	api.GET("/dev-works/:id/stages/:stage/versions/:version", h.getDevArtifact)
	api.GET("/dev-works/:id/stages/:stage/versions/:version/params.csv", h.exportDevParams)
	operator.POST("/dev-works", h.createDevWork)
	operator.PUT("/dev-works/:id", h.updateDevWork)
	operator.DELETE("/dev-works/:id", h.deleteDevWork)
	api.GET("/dev-works/:id/merge-plan", h.devMergePlan)
	operator.POST("/dev-works/:id/merge", h.mergeDevWork)
	operator.PUT("/dev-works/:id/stages/:stage/content", h.saveDevStage)
	operator.POST("/dev-works/:id/stages/:stage/start-from-base", h.startDevStageFromBase)
	operator.POST("/dev-works/:id/stages/:stage/draft", h.generateDevStage(devwork.GenDraft))
	operator.POST("/dev-works/:id/stages/:stage/revise", h.generateDevStage(devwork.GenRevise))
	operator.POST("/dev-works/:id/stages/:stage/stop", h.devStageAction("stop"))
	operator.POST("/dev-works/:id/stages/:stage/finalize", h.finalizeDevStage)
	operator.POST("/dev-works/:id/stages/:stage/reopen", h.devStageAction("reopen"))
	operator.POST("/dev-works/:id/stages/:stage/keep", h.devStageAction("keep"))
	// 组织约束：看：所有人；改本环境约束：运维；改项目通用约束：commonLibraryRole（各环境都会用到）
	api.GET("/dev-constraints", h.getDevConstraints)
	operator.PUT("/dev-constraints", h.saveDevConstraints)
	// 开发资料按类别管理（devwork/layout.go）：看、导出：所有人；改类别结构：commonLibraryRole（项目里各环境都受影响）
	api.GET("/dev-layout", h.getDevLayout)
	operator.PUT("/dev-layout", h.saveDevLayout)
	api.GET("/dev-docs", h.listDevDocs)
	api.GET("/dev-docs/export.zip", h.exportDevDocs)
}

// devWorkError 把开发助手的错误换成 HTTP 状态码。
func devWorkError(c *gin.Context, err error) {
	var (
		confirm  *devwork.ConfirmError
		conflict *devwork.MergeConflictError
	)
	switch {
	case errors.As(err, &conflict):
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": err.Error(), "plan": conflict.Plan})
	case errors.As(err, &confirm):
		errs := confirm.Errors
		if errs == nil {
			errs = []string{}
		}
		mismatches := confirm.Mismatches
		if mismatches == nil {
			mismatches = []string{}
		}
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": err.Error(),
			"confirm": gin.H{"pending": confirm.Pending, "errors": errs, "mismatches": mismatches}})
	case errors.Is(err, devwork.ErrNotFound):
		errorJSON(c, http.StatusNotFound, err.Error())
	case errors.Is(err, devwork.ErrBusy), errors.Is(err, devwork.ErrConflict):
		errorJSON(c, http.StatusConflict, err.Error())
	case errors.Is(err, devwork.ErrInvalid), errors.Is(err, devwork.ErrState), errors.Is(err, devwork.ErrBudget):
		errorJSON(c, http.StatusBadRequest, err.Error())
	default:
		errorJSON(c, http.StatusInternalServerError, err.Error())
	}
}

// devStageParams 读地址里的开发单和阶段编号。
func devStageParams(c *gin.Context) (uint, uint, bool) {
	id, ok := idParam(c)
	if !ok {
		return 0, 0, false
	}
	stage, err := strconv.ParseUint(c.Param("stage"), 10, 64)
	if err != nil || stage == 0 {
		errorJSON(c, http.StatusBadRequest, "阶段编号必须是正整数")
		return 0, 0, false
	}
	return id, uint(stage), true
}

// listDevWorks 列出一个项目环境的开发单，并返回新建表单要用的选项。GET /dev-works?project_id=&environment=
func (h *Handlers) listDevWorks(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok {
		return
	}
	works, err := h.DevWorks.List(c.Request.Context(), scope)
	if err != nil {
		devWorkError(c, err)
		return
	}
	layout, err := h.DevWorks.GetLayout(c.Request.Context(), scope.ProjectID)
	if err != nil {
		devWorkError(c, err)
		return
	}
	limits := h.DevWorks.DefaultLimits()
	c.JSON(http.StatusOK, gin.H{
		"works":          works,
		"focus_options":  devwork.FocusOptions,
		"default_stages": layout.DefaultStages(),
		"layout":         layout,
		"limits":         gin.H{"max_iterations": limits.MaxIterations, "max_tokens": limits.MaxTokens, "timeout_minutes": limits.TimeoutMinutes},
	})
}

// getDevWork 打开一张开发单。GET /dev-works/:id
func (h *Handlers) getDevWork(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	d, err := h.DevWorks.Get(c.Request.Context(), id)
	if err != nil {
		devWorkError(c, err)
		return
	}
	c.JSON(http.StatusOK, d)
}

type createDevWorkRequest struct {
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	devwork.WorkInput
}

// createDevWork 新建开发单（运维）。POST /dev-works
func (h *Handlers) createDevWork(c *gin.Context) {
	var req createDevWorkRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	scope := inventory.Scope{ProjectID: req.ProjectID, Environment: req.Environment}
	d, err := h.DevWorks.Create(c.Request.Context(), scope, req.WorkInput, actorOf(c))
	if err != nil {
		devWorkError(c, err)
		return
	}
	h.audit(c, "devwork.create", "devwork", strconv.Itoa(int(d.ID)), fmt.Sprintf("新建开发单 #%d「%s」（%d 个阶段）", d.ID, d.Name, len(d.Stages)), nil)
	c.JSON(http.StatusCreated, d)
}

// updateDevWork 修改开发单（运维）。PUT /dev-works/:id
func (h *Handlers) updateDevWork(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var in devwork.WorkInput
	if err := c.ShouldBindJSON(&in); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	d, err := h.DevWorks.Update(c.Request.Context(), id, in, actorOf(c))
	if err != nil {
		devWorkError(c, err)
		return
	}
	h.audit(c, "devwork.update", "devwork", strconv.Itoa(int(id)), fmt.Sprintf("修改开发单 #%d「%s」", id, d.Name), nil)
	c.JSON(http.StatusOK, d)
}

// deleteDevWork 删除开发单（运维）。已经发布进知识库的文档不删。DELETE /dev-works/:id
func (h *Handlers) deleteDevWork(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	w, err := h.DevWorks.Delete(c.Request.Context(), id)
	if err != nil {
		devWorkError(c, err)
		return
	}
	h.audit(c, "devwork.delete", "devwork", strconv.Itoa(int(id)), fmt.Sprintf("删除开发单 #%d「%s」", id, w.Name), nil)
	c.Status(http.StatusNoContent)
}

// devMergePlan 合并前的预览：每个阶段合并到哪一篇开发资料、哪些在起草后被改过要确认。GET /dev-works/:id/merge-plan
func (h *Handlers) devMergePlan(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	plan, err := h.DevWorks.PlanMerge(c.Request.Context(), id)
	if err != nil {
		devWorkError(c, err)
		return
	}
	c.JSON(http.StatusOK, plan)
}

type mergeDevWorkRequest struct {
	devwork.MergeInput
}

// mergeDevWork 把全部定稿合并进开发资料（运维）：每篇出新版本。有要确认的文档时没带 overwrite 返回 409 和预览。
// 写进通用库的（开发资料放在通用库，或者要更新的文档在通用库里）要 commonLibraryRole。POST /dev-works/:id/merge
func (h *Handlers) mergeDevWork(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req mergeDevWorkRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	plan, err := h.DevWorks.PlanMerge(c.Request.Context(), id)
	if err != nil {
		devWorkError(c, err)
		return
	}
	d, err := h.DevWorks.Get(c.Request.Context(), id)
	if err != nil {
		devWorkError(c, err)
		return
	}
	libs := map[string]bool{}
	for _, t := range plan.Targets {
		env := t.Environment
		if t.DocumentID == nil {
			env = plan.Environment
		}
		libs[env] = true
	}
	for env := range libs {
		if !h.canWriteLibrary(c, kbapi.Library{ProjectID: d.ProjectID, Environment: env}) {
			return
		}
	}
	res, err := h.DevWorks.Merge(c.Request.Context(), id, req.MergeInput, actorOf(c))
	if err != nil {
		devWorkError(c, err)
		return
	}
	created, updated := 0, 0
	for _, doc := range res.Documents {
		switch {
		case doc.Created:
			created++
		case !doc.Unchanged:
			updated++
		}
	}
	h.audit(c, "devwork.merge", "devwork", strconv.Itoa(int(id)),
		fmt.Sprintf("开发单 #%d「%s」合并进开发资料（新建 %d 篇、更新 %d 篇）", id, res.Work.Name, created, updated), nil)
	c.JSON(http.StatusOK, res)
}

// getDevStage 打开一个阶段：版本列表和当前版本。GET /dev-works/:id/stages/:stage
func (h *Handlers) getDevStage(c *gin.Context) {
	id, stage, ok := devStageParams(c)
	if !ok {
		return
	}
	d, err := h.DevWorks.GetStage(c.Request.Context(), id, stage)
	if err != nil {
		devWorkError(c, err)
		return
	}
	c.JSON(http.StatusOK, d)
}

// devArtifact 读地址里指定的一版产物。
func (h *Handlers) devArtifact(c *gin.Context) (*devwork.Artifact, bool) {
	id, stage, ok := devStageParams(c)
	if !ok {
		return nil, false
	}
	version, err := strconv.Atoi(c.Param("version"))
	if err != nil || version <= 0 {
		errorJSON(c, http.StatusBadRequest, "版本号必须是正整数")
		return nil, false
	}
	a, err := h.DevWorks.GetArtifact(c.Request.Context(), id, stage, version)
	if err != nil {
		devWorkError(c, err)
		return nil, false
	}
	return a, true
}

// getDevArtifact 读某一版产物（版本对比用）。GET /dev-works/:id/stages/:stage/versions/:version
func (h *Handlers) getDevArtifact(c *gin.Context) {
	if a, ok := h.devArtifact(c); ok {
		c.JSON(http.StatusOK, a)
	}
}

// exportDevParams 把参数表导出成 CSV（Excel 能直接打开）。GET /dev-works/:id/stages/:stage/versions/:version/params.csv
func (h *Handlers) exportDevParams(c *gin.Context) {
	a, ok := h.devArtifact(c)
	if !ok {
		return
	}
	if a.Kind != devwork.ArtifactParams {
		errorJSON(c, http.StatusBadRequest, "这个阶段不是参数表")
		return
	}
	name := fmt.Sprintf("开发单%d-参数表-v%d.csv", a.WorkID, a.Version)
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="params-v%d.csv"; filename*=UTF-8''%s`, a.Version, url.PathEscape(name)))
	c.Data(http.StatusOK, "text/csv; charset=utf-8", devwork.ParamsCSV(a.Params))
}

// saveDevStage 保存人直接编辑的内容，成为新的一版（运维）。PUT /dev-works/:id/stages/:stage/content
func (h *Handlers) saveDevStage(c *gin.Context) {
	id, stage, ok := devStageParams(c)
	if !ok {
		return
	}
	var in devwork.EditInput
	if err := c.ShouldBindJSON(&in); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	a, err := h.DevWorks.SaveEdit(c.Request.Context(), id, stage, in, actorOf(c))
	if err != nil {
		devWorkError(c, err)
		return
	}
	h.audit(c, "devwork.edit", "devwork", strconv.Itoa(int(id)), fmt.Sprintf("开发单 #%d 阶段 #%d 保存第 %d 版", id, stage, a.Version), nil)
	c.JSON(http.StatusOK, a)
}

type devGenerateRequest struct {
	Instruction string `json:"instruction"`
}

// generateDevStage 让 Agent 起草或按意见修改（运维），排进后台后马上返回。
// startDevStageFromBase 把要合并到的那篇开发资料的现状存成一版，人直接在上面改（运维）。
// POST /dev-works/:id/stages/:stage/start-from-base
func (h *Handlers) startDevStageFromBase(c *gin.Context) {
	id, stage, ok := devStageParams(c)
	if !ok {
		return
	}
	a, err := h.DevWorks.StartFromBase(c.Request.Context(), id, stage, actorOf(c))
	if err != nil {
		devWorkError(c, err)
		return
	}
	h.audit(c, "devwork.stage.start_from_base", "devwork", strconv.Itoa(int(id)),
		fmt.Sprintf("开发单 #%d 阶段 #%d 从开发资料的现状开始（第 %d 版）", id, stage, a.Version), nil)
	c.JSON(http.StatusOK, a)
}

// POST /dev-works/:id/stages/:stage/draft、/revise
func (h *Handlers) generateDevStage(mode string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, stage, ok := devStageParams(c)
		if !ok {
			return
		}
		var req devGenerateRequest
		if c.Request.ContentLength != 0 {
			if err := c.ShouldBindJSON(&req); err != nil {
				errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
				return
			}
		}
		var (
			st  *devwork.Stage
			err error
		)
		if mode == devwork.GenRevise {
			st, err = h.DevWorks.Revise(c.Request.Context(), id, stage, req.Instruction, actorOf(c))
		} else {
			st, err = h.DevWorks.Draft(c.Request.Context(), id, stage, req.Instruction, actorOf(c))
		}
		if err != nil {
			devWorkError(c, err)
			return
		}
		what := map[string]string{devwork.GenDraft: "起草", devwork.GenRevise: "按意见修改"}[mode]
		h.audit(c, "devwork."+mode, "devwork", strconv.Itoa(int(id)), fmt.Sprintf("开发单 #%d 阶段「%s」让 Agent %s", id, st.Name, what), nil)
		c.JSON(http.StatusAccepted, st)
	}
}

type devFinalizeRequest struct {
	AcceptIssues bool `json:"accept_issues"`
}

// finalizeDevStage 定稿（运维）。还有待确认的参数、检查出错误、和前面阶段对不上时返回 409 和问题清单，
// 确认后带 accept_issues 再调。
// POST /dev-works/:id/stages/:stage/finalize
func (h *Handlers) finalizeDevStage(c *gin.Context) {
	id, stage, ok := devStageParams(c)
	if !ok {
		return
	}
	var req devFinalizeRequest
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
			return
		}
	}
	st, err := h.DevWorks.Finalize(c.Request.Context(), id, stage, req.AcceptIssues, actorOf(c))
	if err != nil {
		devWorkError(c, err)
		return
	}
	summary := fmt.Sprintf("开发单 #%d 阶段「%s」第 %d 版定稿", id, st.Name, st.CurrentVersion)
	if req.AcceptIssues {
		summary += "（确认了待确认参数或检查问题）"
	}
	h.audit(c, "devwork.finalize", "devwork", strconv.Itoa(int(id)), summary, nil)
	c.JSON(http.StatusOK, st)
}

// devStageAction 是停止起草、重新打开、保持不变这几个按钮（运维）。
func (h *Handlers) devStageAction(action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, stage, ok := devStageParams(c)
		if !ok {
			return
		}
		ctx, by := c.Request.Context(), actorOf(c)
		var (
			st      *devwork.Stage
			err     error
			summary string
		)
		switch action {
		case "stop":
			st, err = h.DevWorks.Stop(ctx, id, stage, by)
			if err == nil {
				summary = fmt.Sprintf("开发单 #%d 阶段「%s」停止起草", id, st.Name)
			}
		case "reopen":
			var marked int
			st, marked, err = h.DevWorks.Reopen(ctx, id, stage, by)
			if err == nil {
				summary = fmt.Sprintf("开发单 #%d 阶段「%s」重新打开（后面 %d 个阶段标为需要更新）", id, st.Name, marked)
			}
		case "keep":
			st, err = h.DevWorks.KeepAsIs(ctx, id, stage, by)
			if err == nil {
				summary = fmt.Sprintf("开发单 #%d 阶段「%s」确认不用更新", id, st.Name)
			}
		}
		if err != nil {
			devWorkError(c, err)
			return
		}
		h.audit(c, "devwork."+action, "devwork", strconv.Itoa(int(id)), summary, nil)
		c.JSON(http.StatusOK, st)
	}
}

// getDevConstraints 读一个环境的组织约束（项目通用 + 本环境）。GET /dev-constraints?project_id=&environment=
func (h *Handlers) getDevConstraints(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok {
		return
	}
	cs, err := h.DevWorks.GetConstraints(c.Request.Context(), scope)
	if err != nil {
		devWorkError(c, err)
		return
	}
	c.JSON(http.StatusOK, cs)
}

type saveDevConstraintsRequest struct {
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"` // 空：项目通用约束
	devwork.ConstraintInput
}

// saveDevConstraints 保存一份组织约束（运维；项目通用约束要 commonLibraryRole）。PUT /dev-constraints
func (h *Handlers) saveDevConstraints(c *gin.Context) {
	var req saveDevConstraintsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	if req.ProjectID == "" {
		errorJSON(c, http.StatusBadRequest, "需要 project_id")
		return
	}
	if req.Environment == "" && !principalOf(c).Role.Allows(commonLibraryRole) {
		errorJSON(c, http.StatusForbidden, fmt.Sprintf(
			"项目通用约束各环境的开发单都会用到，只有「%s」能改；只跟一个环境有关的要求请写进本环境约束", commonLibraryRole.Label()))
		return
	}
	saved, err := h.DevWorks.SaveConstraints(c.Request.Context(), req.ProjectID, req.Environment, req.ConstraintInput, actorOf(c))
	if err != nil {
		devWorkError(c, err)
		return
	}
	which := "项目通用约束"
	if saved.Environment != "" {
		which = "环境 " + saved.Environment + " 的约束"
	}
	h.audit(c, "devwork.constraints", "devwork_constraints", saved.ProjectID+"/"+saved.Environment,
		fmt.Sprintf("修改项目 %s 的%s", saved.ProjectID, which), nil)
	c.JSON(http.StatusOK, saved)
}

// getDevLayout 读项目的开发资料类别结构（没保存过时是默认的三类）。GET /dev-layout?project_id=
func (h *Handlers) getDevLayout(c *gin.Context) {
	project, ok := projectParam(c)
	if !ok {
		return
	}
	layout, err := h.DevWorks.GetLayout(c.Request.Context(), project)
	if err != nil {
		devWorkError(c, err)
		return
	}
	c.JSON(http.StatusOK, layout)
}

type saveDevLayoutRequest struct {
	ProjectID string `json:"project_id"`
	devwork.LayoutInput
}

// saveDevLayout 保存项目的开发资料类别结构（commonLibraryRole：项目里各环境的开发单都按它合并）。PUT /dev-layout
func (h *Handlers) saveDevLayout(c *gin.Context) {
	var req saveDevLayoutRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	if req.ProjectID == "" {
		errorJSON(c, http.StatusBadRequest, "需要 project_id")
		return
	}
	if !principalOf(c).Role.Allows(commonLibraryRole) {
		errorJSON(c, http.StatusForbidden, fmt.Sprintf("开发资料的类别是整个项目共用的，只有「%s」能改", commonLibraryRole.Label()))
		return
	}
	res, err := h.DevWorks.SaveLayout(c.Request.Context(), req.ProjectID, req.LayoutInput, actorOf(c))
	if err != nil {
		devWorkError(c, err)
		return
	}
	names := make([]string, 0, len(res.Layout.Categories))
	for _, cat := range res.Layout.Categories {
		names = append(names, cat.Name)
	}
	h.audit(c, "devwork.layout", "dev_layout", res.Layout.ProjectID,
		fmt.Sprintf("修改项目 %s 的开发资料类别：%s/%s", res.Layout.ProjectID, res.Layout.Root, strings.Join(names, "、")), nil)
	c.JSON(http.StatusOK, res)
}

// listDevDocs 按类别列出一个环境看到的开发资料。GET /dev-docs?project_id=&environment=
func (h *Handlers) listDevDocs(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok {
		return
	}
	docs, err := h.DevWorks.ListDevDocs(c.Request.Context(), scope)
	if err != nil {
		devWorkError(c, err)
		return
	}
	c.JSON(http.StatusOK, docs)
}

// exportDevDocs 把开发资料打成 zip（开发资料/类别/标题.md、参数表是 .yaml），解压到 Git 仓库里覆盖后提交。
// GET /dev-docs/export.zip?project_id=&environment=
func (h *Handlers) exportDevDocs(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok {
		return
	}
	data, name, err := h.DevWorks.ExportDevDocs(c.Request.Context(), scope)
	if err != nil {
		devWorkError(c, err)
		return
	}
	c.Header("Content-Disposition", contentDisposition("attachment", name))
	c.Data(http.StatusOK, "application/zip", data)
}

// commonLibraryRole 是改项目通用库、项目通用约束、开发资料类别需要的角色：通用的东西各环境都会用到，放错了影响所有环境。
var commonLibraryRole = access.RoleAdmin

// canWriteLibrary 检查当前账号能不能把开发资料发布进这个库：环境库要“运维”（路由上已经检查过），通用库要 commonLibraryRole。
func (h *Handlers) canWriteLibrary(c *gin.Context, lib kbapi.Library) bool {
	if lib.Common() && !principalOf(c).Role.Allows(commonLibraryRole) {
		errorJSON(c, http.StatusForbidden, fmt.Sprintf(
			"项目通用库各环境都会查到，只有「%s」能改；只跟一个环境有关的资料请放进那个环境的环境库", commonLibraryRole.Label()))
		return false
	}
	return true
}

// projectParam 读查询参数 project_id。
func projectParam(c *gin.Context) (string, bool) {
	project := c.Query("project_id")
	if project == "" {
		errorJSON(c, http.StatusBadRequest, "需要查询参数 project_id")
		return "", false
	}
	return project, true
}
