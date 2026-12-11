package httpapi

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
)

// 知识库的“库”（见 docs/design/19-知识库按环境切割.md）：每个环境一个环境库、每个项目一个通用库。
//   - 查看类接口用查询参数 project_id + environment 指定库（environment 为空是通用库）；
//   - 往库里新建、上传要明确说放进哪个库：environment 填环境 ID，或者 common=true 表示项目通用库，
//     两个都没填时拒绝（防止漏传环境、悄悄进了所有环境都查得到的通用库）；
//   - 通用库各环境都查得到，放错了影响所有环境，所以改通用库里的东西要 commonLibraryRole；
//   - 把文档或目录换到别的库只有管理员能做。

// commonLibraryRole 是改项目通用库（上传、新建、编辑、删除、移动……）需要的角色。
var commonLibraryRole = access.RoleAdmin

// libraryQuery 读查询参数 project_id 和 environment（为空表示项目通用库）。
func libraryQuery(c *gin.Context) (rag.Library, bool) {
	project, ok := projectParam(c)
	if !ok {
		return rag.Library{}, false
	}
	return rag.Library{ProjectID: project, Environment: strings.TrimSpace(c.Query("environment"))}, true
}

// libraryForWrite 检查“放进哪个库”：项目和环境要在资源登记里，通用库要明确 common=true 并且角色够。
func (h *Handlers) libraryForWrite(c *gin.Context, project, environment string, common bool) (rag.Library, bool) {
	environment = strings.TrimSpace(environment)
	if _, err := h.Inventory.Project(project); err != nil {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return rag.Library{}, false
	}
	lib := rag.Library{ProjectID: project, Environment: environment}
	switch {
	case common && environment != "":
		errorJSON(c, http.StatusBadRequest, "environment 和 common 只能填一个：放进环境库填环境，放进通用库填 common")
		return lib, false
	case !common && environment == "":
		errorJSON(c, http.StatusBadRequest, "没有指定放进哪个库：环境库请填 environment，项目通用库请填 common=true")
		return lib, false
	case !common:
		if _, err := h.Inventory.Environment(inventory.Scope{ProjectID: project, Environment: environment}); err != nil {
			errorJSON(c, http.StatusBadRequest, err.Error())
			return lib, false
		}
	}
	return lib, h.canWriteLibrary(c, lib)
}

// canWriteLibrary 检查当前账号能不能改这个库：环境库要“运维”（路由上已经检查过），通用库要 commonLibraryRole。
func (h *Handlers) canWriteLibrary(c *gin.Context, lib rag.Library) bool {
	if lib.Common() && !principalOf(c).Role.Allows(commonLibraryRole) {
		errorJSON(c, http.StatusForbidden, fmt.Sprintf(
			"项目通用库各环境都会查到，只有「%s」能改；只跟一个环境有关的资料请放进那个环境的环境库", commonLibraryRole.Label()))
		return false
	}
	return true
}

// guardKBDocument 放在改文档的接口前面：文档在通用库里时检查角色（回收站里的文档也算）。
func (h *Handlers) guardKBDocument(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		c.Abort()
		return
	}
	lib, err := h.Knowledge.DocumentLibrary(c.Request.Context(), id)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	if !h.canWriteLibrary(c, lib) {
		c.Abort()
	}
}

// guardKBFolder 放在改目录的接口前面：目录在通用库里时检查角色。
func (h *Handlers) guardKBFolder(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		c.Abort()
		return
	}
	lib, err := h.Knowledge.FolderLibrary(c.Request.Context(), id)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	if !h.canWriteLibrary(c, lib) {
		c.Abort()
	}
}

// libraryMoveRequest 是把文档或目录换到别的库的请求：environment 填环境 ID，或 common=true 表示项目通用库。
type libraryMoveRequest struct {
	Environment string `json:"environment"`
	Common      bool   `json:"common"`
	FolderID    *uint  `json:"folder_id"` // 只对文档有用：放进目标库的哪个目录，空表示根目录
}

// moveKBDocumentLibrary POST /knowledge/documents/:id/library（只有管理员）
func (h *Handlers) moveKBDocumentLibrary(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req libraryMoveRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	from, err := h.Knowledge.DocumentLibrary(c.Request.Context(), id)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	to, ok := h.libraryForWrite(c, from.ProjectID, req.Environment, req.Common)
	if !ok {
		return
	}
	if h.rejectSyncedTarget(c, req.FolderID) {
		return
	}
	doc, err := h.Knowledge.MoveDocumentToLibrary(c.Request.Context(), id, to.Environment, req.FolderID, actorOf(c))
	if err != nil {
		knowledgeError(c, err)
		return
	}
	h.audit(c, "knowledge.document.library", "kb_document", strconv.Itoa(int(id)),
		fmt.Sprintf("把文档《%s》从%s移到%s", doc.Title, rag.LibraryLabel(from.Environment), rag.LibraryLabel(to.Environment)),
		gin.H{"from": from.Environment, "to": to.Environment})
	c.JSON(http.StatusOK, doc)
}

// moveKBFolderLibrary POST /knowledge/folders/:id/library（只有管理员；子目录和文档一起移，放在目标库的根目录）
func (h *Handlers) moveKBFolderLibrary(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req libraryMoveRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	from, err := h.Knowledge.FolderLibrary(c.Request.Context(), id)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	to, ok := h.libraryForWrite(c, from.ProjectID, req.Environment, req.Common)
	if !ok {
		return
	}
	folder, moved, err := h.Knowledge.MoveFolderToLibrary(c.Request.Context(), id, to.Environment, actorOf(c))
	if err != nil {
		knowledgeError(c, err)
		return
	}
	h.audit(c, "knowledge.folder.library", "kb_folder", strconv.Itoa(int(id)),
		fmt.Sprintf("把目录「%s」（%d 篇文档）从%s移到%s", folder.Name, moved,
			rag.LibraryLabel(from.Environment), rag.LibraryLabel(to.Environment)),
		gin.H{"from": from.Environment, "to": to.Environment, "documents_moved": moved})
	c.JSON(http.StatusOK, gin.H{"folder": folder, "documents_moved": moved})
}
