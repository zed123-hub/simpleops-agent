package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/kbsync"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
)

// 知识库更新策略（docs/design/26-知识库更新策略.md）：知识库文件夹绑定 Git 仓库目录，定时或手动同步。
//   - 查看来源和同步记录：登录即可；
//   - 绑定、改设置、解除绑定、测试连接：管理员（要选凭据，凭据页本来就只有管理员能用）；
//   - 立即同步：运维（通用库里的来源要管理员，和改通用库的规则一样）。
//
// 同步来的文件夹和文档只读：下面的 reject* / guardSynced* 挡住页面上的上传、新建、改正文、移动、删除、恢复。

// kbSyncError 把 kbsync 的错误换成 HTTP 状态码。
func kbSyncError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, kbsync.ErrNotFound), errors.Is(err, kbsync.ErrRunGone):
		errorJSON(c, http.StatusNotFound, err.Error())
	case errors.Is(err, kbsync.ErrBusy):
		errorJSON(c, http.StatusConflict, err.Error())
	case errors.Is(err, kbsync.ErrInvalid):
		errorJSON(c, http.StatusBadRequest, err.Error())
	default:
		knowledgeError(c, err)
	}
}

// gitSourceRequest 是绑定、修改、测试来源的请求：放在哪个库（新建时）+ 来源设置。
type gitSourceRequest struct {
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	Common      bool   `json:"common"`
	kbsync.Input
}

// listGitSources GET /knowledge/git-sources?project_id=&environment=
func (h *Handlers) listGitSources(c *gin.Context) {
	lib, ok := libraryQuery(c)
	if !ok {
		return
	}
	list, err := h.GitSync.List(c.Request.Context(), lib)
	if err != nil {
		kbSyncError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"sources": list})
}

// getGitSource GET /knowledge/git-sources/:id
func (h *Handlers) getGitSource(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	src, err := h.GitSync.Get(c.Request.Context(), id)
	if err != nil {
		kbSyncError(c, err)
		return
	}
	c.JSON(http.StatusOK, src)
}

// createGitSource POST /knowledge/git-sources（管理员）：绑定文件夹并马上同步一次。
func (h *Handlers) createGitSource(c *gin.Context) {
	var req gitSourceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	lib, ok := h.libraryForWrite(c, req.ProjectID, req.Environment, req.Common)
	if !ok {
		return
	}
	if req.FolderID != nil {
		if folderLib, err := h.Knowledge.FolderLibrary(c.Request.Context(), *req.FolderID); err != nil {
			knowledgeError(c, err)
			return
		} else if folderLib != lib {
			errorJSON(c, http.StatusBadRequest, "文件夹不在这个库里")
			return
		}
	}
	src, run, err := h.GitSync.Create(c.Request.Context(), lib, req.Input, actorOf(c))
	if err != nil {
		kbSyncError(c, err)
		return
	}
	h.audit(c, "knowledge.git.create", "kb_git_source", strconv.Itoa(int(src.ID)),
		fmt.Sprintf("把%s的文件夹 #%d 绑定到 Git 来源「%s」（分支 %s，%s）", rag.LibraryLabel(lib.Environment), src.FolderID,
			src.Name, src.Branch, src.Schedule.Describe()),
		gin.H{"folder_id": src.FolderID, "branch": src.Branch, "path": src.Path, "include_code": src.IncludeCode,
			"schedule": src.Schedule, "credential": src.CredentialRef != ""})
	c.JSON(http.StatusCreated, gin.H{"source": src, "run": run})
}

// updateGitSource PUT /knowledge/git-sources/:id（管理员）
func (h *Handlers) updateGitSource(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req gitSourceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	if !h.canWriteGitSource(c, id) {
		return
	}
	src, err := h.GitSync.Update(c.Request.Context(), id, req.Input, actorOf(c))
	if err != nil {
		kbSyncError(c, err)
		return
	}
	h.audit(c, "knowledge.git.update", "kb_git_source", strconv.Itoa(int(id)),
		fmt.Sprintf("修改 Git 来源「%s」（分支 %s，%s，%s）", src.Name, src.Branch, src.Schedule.Describe(), enabledText(src.Enabled)),
		gin.H{"branch": src.Branch, "path": src.Path, "include_code": src.IncludeCode, "schedule": src.Schedule,
			"notify_mode": src.NotifyMode, "enabled": src.Enabled, "credential": src.CredentialRef != ""})
	c.JSON(http.StatusOK, src)
}

func enabledText(on bool) string {
	if on {
		return "定时同步开启"
	}
	return "定时同步停用"
}

// deleteGitSource DELETE /knowledge/git-sources/:id?trash_documents=1（管理员）：解除绑定。
func (h *Handlers) deleteGitSource(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	if !h.canWriteGitSource(c, id) {
		return
	}
	trash := c.Query("trash_documents") == "1" || c.Query("trash_documents") == "true"
	src, moved, err := h.GitSync.Delete(c.Request.Context(), id, trash, actorOf(c))
	if err != nil {
		kbSyncError(c, err)
		return
	}
	summary := fmt.Sprintf("解除 Git 来源「%s」的绑定，文件夹 #%d 变回普通文件夹", src.Name, src.FolderID)
	if trash {
		summary += fmt.Sprintf("，%d 篇同步来的文档移进回收站", moved)
	}
	h.audit(c, "knowledge.git.delete", "kb_git_source", strconv.Itoa(int(id)), summary, gin.H{"documents_trashed": moved})
	c.JSON(http.StatusOK, gin.H{"documents_trashed": moved})
}

// testGitSource POST /knowledge/git-sources/test（管理员）：连一次仓库，看分支、目录在不在，会收几个文件。
func (h *Handlers) testGitSource(c *gin.Context) {
	var req gitSourceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	if _, err := h.Inventory.Project(req.ProjectID); err != nil {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	lib := rag.Library{ProjectID: req.ProjectID, Environment: req.Environment}
	res, err := h.GitSync.Test(c.Request.Context(), lib, req.Input)
	if err != nil {
		if errors.Is(err, kbsync.ErrInvalid) {
			errorJSON(c, http.StatusBadRequest, err.Error())
			return
		}
		// 连不上、认证失败等：照常返回 200，页面显示原因。
		c.JSON(http.StatusOK, gin.H{"ok": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "result": res})
}

// syncGitSource POST /knowledge/git-sources/:id/sync（运维；通用库里的来源要管理员）：立即同步。
func (h *Handlers) syncGitSource(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	if !h.canWriteGitSource(c, id) {
		return
	}
	run, err := h.GitSync.Trigger(c.Request.Context(), id, kbsync.TriggerManual, actorOf(c))
	if err != nil {
		kbSyncError(c, err)
		return
	}
	h.audit(c, "knowledge.git.sync", "kb_git_source", strconv.Itoa(int(id)), fmt.Sprintf("立即同步 Git 来源 #%d", id), nil)
	c.JSON(http.StatusAccepted, run)
}

// listGitRuns GET /knowledge/git-sources/:id/runs
func (h *Handlers) listGitRuns(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	runs, err := h.GitSync.Runs(c.Request.Context(), id, limit)
	if err != nil {
		kbSyncError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"runs": runs})
}

// getGitRun GET /knowledge/git-sources/:id/runs/:run
func (h *Handlers) getGitRun(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	runID, err := strconv.ParseUint(c.Param("run"), 10, 64)
	if err != nil || runID == 0 {
		errorJSON(c, http.StatusBadRequest, "同步记录 ID 必须是正整数")
		return
	}
	run, err := h.GitSync.Run(c.Request.Context(), id, uint(runID))
	if err != nil {
		kbSyncError(c, err)
		return
	}
	c.JSON(http.StatusOK, run)
}

// canWriteGitSource 检查当前账号能不能操作这个来源（通用库里的要 commonLibraryRole）。
func (h *Handlers) canWriteGitSource(c *gin.Context, id uint) bool {
	src, err := h.GitSync.Get(c.Request.Context(), id)
	if err != nil {
		kbSyncError(c, err)
		return false
	}
	return h.canWriteLibrary(c, rag.Library{ProjectID: src.ProjectID, Environment: src.Environment})
}

// ---- 同步来的文件夹和文档只读 ----

// syncedJSON 返回“只能在 Git 上改”（409）。
func syncedJSON(c *gin.Context, msg string) {
	c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": msg, "synced": true})
}

// rejectSyncedTarget 往文件夹里放东西（新建文档、子文件夹、上传、移进来）前检查：文件夹从 Git 同步时拒绝。
// folderID 为空是库的根目录，不受限制。返回 true 表示已经拒绝。
func (h *Handlers) rejectSyncedTarget(c *gin.Context, folderID *uint) bool {
	if folderID == nil {
		return false
	}
	synced, err := h.Knowledge.InSyncedTree(c.Request.Context(), *folderID)
	if err != nil {
		knowledgeError(c, err)
		return true
	}
	if synced {
		syncedJSON(c, "这个文件夹从 Git 同步，不能在页面上往里放东西：请把文件提交到 Git 仓库，再点“立即同步”或等定时同步")
		return true
	}
	return false
}

// guardSyncedDocument 放在改文档内容、移动、删除、恢复的接口前面：同步来的文档只能在 Git 上改。
func (h *Handlers) guardSyncedDocument(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		c.Abort()
		return
	}
	synced, err := h.Knowledge.SyncedDocument(c.Request.Context(), id)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	if synced != nil {
		syncedJSON(c, rag.ErrSynced.Error()+"。负责人、核实日期这些说明信息可以照常改")
	}
}

// guardSyncedTree 放在删除目录、把目录换库的接口前面：目录里有从 Git 同步的文件夹时拒绝（先解除绑定）。
func (h *Handlers) guardSyncedTree(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		c.Abort()
		return
	}
	has, err := h.Knowledge.TreeHasSynced(c.Request.Context(), id)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	if has {
		syncedJSON(c, "这个文件夹（或里面的子文件夹）绑定了 Git 同步，请先在文件夹菜单里“解除 Git 绑定”")
	}
}

// guardSyncedSubfolder 放在目录改名、移动的接口前面：同步建出的子文件夹和仓库目录一一对应，不能改；
// 绑定的那一层可以改名、挪位置（不影响同步）。
func (h *Handlers) guardSyncedSubfolder(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		c.Abort()
		return
	}
	synced, err := h.Knowledge.SyncedFolder(c.Request.Context(), id)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	if synced == nil {
		return
	}
	if h.GitSync != nil {
		if src, err := h.GitSync.FolderSource(c.Request.Context(), id); err == nil && src != nil {
			return // 绑定的那一层
		}
	}
	syncedJSON(c, "这个文件夹是从 Git 同步建出来的，和仓库里的目录一一对应，只能在仓库里改名或移动")
}

// kbDocumentResponse 是文档详情：同步来的文档多一个 git（来源、提交、“在 Git 中打开”的链接）。
type kbDocumentResponse struct {
	*rag.DocumentView
	Synced bool                 `json:"synced"` // 在 Git 同步的文件夹里（只读）
	Git    *kbsync.DocumentInfo `json:"git,omitempty"`
}
