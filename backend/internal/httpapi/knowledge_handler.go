package httpapi

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/filestore"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
)

// 知识库接口（设计见 docs/design/12 3.8、3.9、4.4 节，按环境分库见 docs/design/19 和 knowledge_library.go）。
// 查看要“只读”角色；环境库里目录和文档的增删改、评估要“运维”，项目通用库要“管理员”；
// 向量模型、重排模型和检索参数要“管理员”。
// 修改类操作都写操作日志（谁、对哪篇文档、做了什么）。

// knowledgeError 把知识库的错误转成 HTTP 状态码。发现敏感信息时返回 409 和打码后的列表，让页面问用户。
func knowledgeError(c *gin.Context, err error) {
	var sensitive *rag.SensitiveError
	switch {
	case errors.As(err, &sensitive):
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": err.Error(), "sensitive": sensitive.Findings})
	case errors.Is(err, rag.ErrFolderNotFound), errors.Is(err, rag.ErrDocumentNotFound), errors.Is(err, rag.ErrVersionNotFound),
		errors.Is(err, rag.ErrNoFile), errors.Is(err, filestore.ErrNotFound):
		errorJSON(c, http.StatusNotFound, err.Error())
	case errors.Is(err, rag.ErrNameTaken):
		errorJSON(c, http.StatusConflict, err.Error())
	default:
		errorJSON(c, http.StatusBadRequest, err.Error())
	}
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

// optionalID 把查询参数或表单里的 ID 转成 *uint，空字符串表示“根目录”。
func optionalID(raw string) (*uint, error) {
	if raw == "" || raw == "0" || raw == "null" {
		return nil, nil
	}
	n, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || n == 0 {
		return nil, fmt.Errorf("目录 ID 必须是正整数")
	}
	id := uint(n)
	return &id, nil
}

// ---- 目录 ----

// listKBFolders GET /knowledge/folders?project_id=&environment=（environment 为空是通用库）
func (h *Handlers) listKBFolders(c *gin.Context) {
	lib, ok := libraryQuery(c)
	if !ok {
		return
	}
	folders, err := h.Knowledge.ListFolders(c.Request.Context(), lib)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"folders": folders})
}

type kbFolderRequest struct {
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"` // 新建时：放进哪个环境库
	Common      bool   `json:"common"`      // 新建时：放进项目通用库
	ParentID    *uint  `json:"parent_id"`
	Name        string `json:"name"`
}

// createKBFolder POST /knowledge/folders
func (h *Handlers) createKBFolder(c *gin.Context) {
	var req kbFolderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	lib, ok := h.libraryForWrite(c, req.ProjectID, req.Environment, req.Common)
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

// renameKBFolder PATCH /knowledge/folders/:id {name}
func (h *Handlers) renameKBFolder(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req kbFolderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	folder, err := h.Knowledge.RenameFolder(c.Request.Context(), id, req.Name)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, folder)
}

// moveKBFolder POST /knowledge/folders/:id/move {parent_id}
func (h *Handlers) moveKBFolder(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req kbFolderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	if h.rejectSyncedTarget(c, req.ParentID) {
		return
	}
	folder, err := h.Knowledge.MoveFolder(c.Request.Context(), id, req.ParentID)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, folder)
}

// deleteKBFolder DELETE /knowledge/folders/:id（子目录一起删，文档进回收站）
func (h *Handlers) deleteKBFolder(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	moved, err := h.Knowledge.DeleteFolder(c.Request.Context(), id, actorOf(c))
	if err != nil {
		knowledgeError(c, err)
		return
	}
	h.audit(c, "knowledge.folder.delete", "kb_folder", strconv.Itoa(int(id)),
		fmt.Sprintf("删除知识库目录 #%d（%d 篇文档进回收站）", id, moved), gin.H{"documents_moved": moved})
	c.JSON(http.StatusOK, gin.H{"documents_moved": moved})
}

// ---- 文档 ----

// listKBDocuments GET /knowledge/documents?project_id=&environment=&folder_id=&in_folder=1&q=&status=&outdated=1
func (h *Handlers) listKBDocuments(c *gin.Context) {
	lib, ok := libraryQuery(c)
	if !ok {
		return
	}
	folderID, err := optionalID(c.Query("folder_id"))
	if err != nil {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	docs, err := h.Knowledge.ListDocuments(c.Request.Context(), rag.ListFilter{
		Library: lib, InFolder: c.Query("in_folder") == "1", FolderID: folderID,
		Query: c.Query("q"), Status: c.Query("status"), OnlyOutdated: c.Query("outdated") == "1",
	})
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"documents": docs})
}

// getKBDocument GET /knowledge/documents/:id
func (h *Handlers) getKBDocument(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	view, err := h.Knowledge.GetDocument(c.Request.Context(), id)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	resp := kbDocumentResponse{DocumentView: view}
	if synced, err := h.Knowledge.SyncedDocument(c.Request.Context(), id); err == nil && synced != nil {
		resp.Synced = true
	}
	if h.GitSync != nil && view.Origin == rag.OriginGit {
		if info, err := h.GitSync.DocumentInfo(c.Request.Context(), id); err == nil {
			resp.Git = info
		}
	}
	c.JSON(http.StatusOK, resp)
}

// documentRequest 是在页面上新建文档的请求。
type documentRequest struct {
	ProjectID   string   `json:"project_id"`
	Environment string   `json:"environment"` // 放进哪个环境库
	Common      bool     `json:"common"`      // 放进项目通用库
	FolderID    *uint    `json:"folder_id"`
	Title       string   `json:"title"`
	Content     string   `json:"content"`
	Services    []string `json:"services"`
	Owner       string   `json:"owner"`
	ReviewDays  int      `json:"review_days"`
	Note        string   `json:"note"`
	Sensitive   string   `json:"sensitive"` // ""（发现就问）/ mask / keep
}

// createKBDocument POST /knowledge/documents
func (h *Handlers) createKBDocument(c *gin.Context) {
	var req documentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	lib, ok := h.libraryForWrite(c, req.ProjectID, req.Environment, req.Common)
	if !ok {
		return
	}
	if h.rejectSyncedTarget(c, req.FolderID) {
		return
	}
	res, err := h.Knowledge.CreateDocument(c.Request.Context(), rag.DocumentInput{
		ProjectID: lib.ProjectID, Environment: lib.Environment, FolderID: req.FolderID, Title: req.Title, Content: req.Content,
		Services: req.Services, Owner: req.Owner, ReviewDays: req.ReviewDays,
		Note: req.Note, Origin: rag.OriginEditor, Sensitive: req.Sensitive, By: actorOf(c),
	})
	if err != nil {
		knowledgeError(c, err)
		return
	}
	h.audit(c, "knowledge.document.create", "kb_document", strconv.Itoa(int(res.Document.ID)),
		"在"+rag.LibraryLabel(lib.Environment)+"新建文档《"+res.Document.Title+"》", gin.H{"sensitive": res.Sensitive, "environment": lib.Environment})
	c.JSON(http.StatusCreated, res)
}

// uploadKBDocuments POST /knowledge/upload（multipart：files 多个文件或 zip、project_id、environment 或 common=true（放进哪个库）、
// folder_id、sensitive、owner、paths 整个文件夹上传时每个文件的相对路径，和 files 一一对应）
func (h *Handlers) uploadKBDocuments(c *gin.Context) {
	lib, ok := h.libraryForWrite(c, c.PostForm("project_id"), c.PostForm("environment"), c.PostForm("common") == "true")
	if !ok {
		return
	}
	folderID, err := optionalID(c.PostForm("folder_id"))
	if err != nil {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	if h.rejectSyncedTarget(c, folderID) {
		return
	}
	form, err := c.MultipartForm()
	if err != nil {
		errorJSON(c, http.StatusBadRequest, "请选择要上传的文件")
		return
	}
	headers := append(form.File["files"], form.File["file"]...)
	// paths 和 files 按顺序一一对应（浏览器会把文件名里的目录去掉，所以相对路径单独传）；没传或数量对不上时都按单个文件处理。
	paths := form.Value["paths"]
	if len(paths) != len(headers) {
		paths = nil
	}
	var files []rag.UploadedFile
	// 文件不整个读进内存：大于 8MB 的部分 Gin 已写到临时文件，这里只交出可随机读的句柄，
	// 解析时一次只读一个文件（zip 里也是逐个解压），不让内存一下子涨上去。
	defer func() {
		for _, f := range files {
			if closer, ok := f.Source.(io.Closer); ok {
				closer.Close()
			}
		}
	}()
	total := int64(0)
	for i, fh := range headers {
		limit := int64(rag.MaxFileBytes)
		if strings.HasSuffix(strings.ToLower(fh.Filename), ".zip") {
			limit = rag.MaxZipBytes
		}
		if fh.Size > limit {
			errorJSON(c, http.StatusBadRequest, fmt.Sprintf("%s 超过 %dMB", fh.Filename, limit>>20))
			return
		}
		if total += fh.Size; total > rag.MaxZipBytes {
			errorJSON(c, http.StatusBadRequest, fmt.Sprintf("一次上传合计不能超过 %dMB", rag.MaxZipBytes>>20))
			return
		}
		opened, err := fh.Open()
		if err != nil {
			errorJSON(c, http.StatusBadRequest, "读取上传的文件失败")
			return
		}
		file := rag.UploadedFile{Name: fh.Filename, Source: opened, Size: fh.Size}
		if paths != nil {
			file.RelPath = paths[i]
		}
		files = append(files, file)
	}
	res, err := h.Knowledge.Upload(c.Request.Context(), rag.UploadRequest{
		Library: lib, FolderID: folderID, Files: files, Sensitive: c.PostForm("sensitive"),
		Owner: c.PostForm("owner"), By: actorOf(c),
	})
	if err != nil {
		knowledgeError(c, err)
		return
	}
	names := make([]string, 0, len(res.Items))
	for _, item := range res.Items {
		if item.Action == rag.UploadCreated || item.Action == rag.UploadUpdated {
			names = append(names, item.Name)
		}
	}
	h.audit(c, "knowledge.document.upload", "kb_document", "",
		fmt.Sprintf("上传 %d 个文件到%s（新建 %d、更新 %d、跳过 %d、失败 %d）", len(res.Items), rag.LibraryLabel(lib.Environment),
			res.Counts[rag.UploadCreated], res.Counts[rag.UploadUpdated], res.Counts[rag.UploadSkipped], res.Counts[rag.UploadFailed]),
		gin.H{"files": names, "environment": lib.Environment})
	c.JSON(http.StatusOK, res)
}

type contentRequest struct {
	Content   string `json:"content"`
	Note      string `json:"note"`
	Sensitive string `json:"sensitive"`
}

// saveKBContent PUT /knowledge/documents/:id/content（在线编辑保存，内容变了才新建版本）
func (h *Handlers) saveKBContent(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req contentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	res, err := h.Knowledge.SaveContent(c.Request.Context(), id, rag.ContentInput{
		Content: req.Content, Note: req.Note, Sensitive: req.Sensitive, By: actorOf(c),
	})
	if err != nil {
		knowledgeError(c, err)
		return
	}
	if !res.Unchanged {
		h.audit(c, "knowledge.document.edit", "kb_document", strconv.Itoa(int(id)),
			fmt.Sprintf("编辑文档《%s》，保存为第 %d 版", res.Document.Title, res.Version.VersionNo),
			gin.H{"note": req.Note, "sensitive": res.Sensitive})
	}
	c.JSON(http.StatusOK, res)
}

type metaRequest struct {
	Title      string   `json:"title"`
	Services   []string `json:"services"`
	Owner      string   `json:"owner"`
	ReviewDays int      `json:"review_days"`
}

// updateKBMeta PATCH /knowledge/documents/:id（标题、适用服务、负责人、核实周期）
func (h *Handlers) updateKBMeta(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req metaRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	doc, err := h.Knowledge.UpdateMeta(c.Request.Context(), id, rag.MetaInput{
		Title: req.Title, Services: req.Services,
		Owner: req.Owner, ReviewDays: req.ReviewDays, By: actorOf(c),
	})
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, doc)
}

// moveKBDocument POST /knowledge/documents/:id/move {folder_id}
func (h *Handlers) moveKBDocument(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req struct {
		FolderID *uint `json:"folder_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	if h.rejectSyncedTarget(c, req.FolderID) {
		return
	}
	doc, err := h.Knowledge.MoveDocument(c.Request.Context(), id, req.FolderID, actorOf(c))
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, doc)
}

// documentAction 是只需要文档 ID 的操作（标记已核实、发布、驳回、删除、恢复、彻底删除）。
type documentAction struct {
	run     func(h *Handlers, c *gin.Context, id uint) (*rag.Document, error)
	action  string // 操作日志里的动作，为空表示交给通用日志
	summary string // 操作日志里的说明，%s 换成文档标题
}

func (h *Handlers) runDocumentAction(a documentAction) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := idParam(c)
		if !ok {
			return
		}
		doc, err := a.run(h, c, id)
		if err != nil {
			knowledgeError(c, err)
			return
		}
		if a.action != "" {
			h.audit(c, a.action, "kb_document", strconv.Itoa(int(id)), fmt.Sprintf(a.summary, doc.Title), nil)
		}
		c.JSON(http.StatusOK, doc)
	}
}

var (
	verifyDocument = documentAction{run: func(h *Handlers, c *gin.Context, id uint) (*rag.Document, error) {
		return h.Knowledge.MarkVerified(c.Request.Context(), id, actorOf(c))
	}}
	publishDocument = documentAction{run: func(h *Handlers, c *gin.Context, id uint) (*rag.Document, error) {
		return h.Knowledge.PublishDraft(c.Request.Context(), id, actorOf(c))
	}, action: "knowledge.draft.publish", summary: "审核通过并发布草稿《%s》"}
	rejectDocument = documentAction{run: func(h *Handlers, c *gin.Context, id uint) (*rag.Document, error) {
		return h.Knowledge.DeleteDocument(c.Request.Context(), id, actorOf(c))
	}, action: "knowledge.draft.reject", summary: "驳回草稿《%s》（放进回收站）"}
	deleteDocument = documentAction{run: func(h *Handlers, c *gin.Context, id uint) (*rag.Document, error) {
		return h.Knowledge.DeleteDocument(c.Request.Context(), id, actorOf(c))
	}, action: "knowledge.document.delete", summary: "删除文档《%s》（放进回收站）"}
	restoreDocument = documentAction{run: func(h *Handlers, c *gin.Context, id uint) (*rag.Document, error) {
		return h.Knowledge.RestoreDocument(c.Request.Context(), id, actorOf(c))
	}, action: "knowledge.document.restore", summary: "从回收站恢复文档《%s》"}
	purgeDocument = documentAction{run: func(h *Handlers, c *gin.Context, id uint) (*rag.Document, error) {
		return h.Knowledge.PurgeDocument(c.Request.Context(), id)
	}, action: "knowledge.document.purge", summary: "彻底删除文档《%s》（不能恢复）"}
)

// reindexKBDocument POST /knowledge/documents/:id/reindex（页面上的“重试”）
func (h *Handlers) reindexKBDocument(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	if err := h.Knowledge.RetryIndex(c.Request.Context(), id); err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"queued": true})
}

// reparseKBDocument POST /knowledge/documents/:id/reparse（按原件重新解析，图片全部重新识别）
func (h *Handlers) reparseKBDocument(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	res, err := h.Knowledge.Reparse(c.Request.Context(), id, actorOf(c))
	if err != nil {
		knowledgeError(c, err)
		return
	}
	summary := "按原件重新解析"
	if res.ImagesPending > 0 {
		summary += fmt.Sprintf("，%d 张图片在后台重新识别", res.ImagesPending)
	}
	h.audit(c, "knowledge.document.reparse", "kb_document", strconv.Itoa(int(id)), summary, nil)
	c.JSON(http.StatusOK, res)
}

// listKBVersions GET /knowledge/documents/:id/versions
func (h *Handlers) listKBVersions(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	versions, err := h.Knowledge.ListVersions(c.Request.Context(), id)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"versions": versions})
}

// versionNoParam 读路径参数 :no（版本号）。
func versionNoParam(c *gin.Context) (int, bool) {
	no, err := strconv.Atoi(c.Param("no"))
	if err != nil || no <= 0 {
		errorJSON(c, http.StatusBadRequest, "版本号必须是正整数")
		return 0, false
	}
	return no, true
}

// getKBVersion GET /knowledge/documents/:id/versions/:no（某一版的全文，来源卡片看“当时引用的原文”也用它）
func (h *Handlers) getKBVersion(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	no, ok := versionNoParam(c)
	if !ok {
		return
	}
	v, err := h.Knowledge.GetVersion(c.Request.Context(), id, no)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, v)
}

// kbVersionFile 读某一版的原件信息，并检查当前用户能不能看原件：
// 文字版打过码的版本，原件里仍是敏感信息的原文，只有运维及以上能看（只读角色只能看打码后的文字版）。
func (h *Handlers) kbVersionFile(c *gin.Context) (*rag.VersionFile, bool) {
	id, ok := idParam(c)
	if !ok {
		return nil, false
	}
	no, ok := versionNoParam(c)
	if !ok {
		return nil, false
	}
	f, err := h.Knowledge.GetVersionFile(c.Request.Context(), id, no)
	if err != nil {
		knowledgeError(c, err)
		return nil, false
	}
	if f.Masked > 0 && !principalOf(c).Role.Allows(access.RoleOperator) {
		errorJSON(c, http.StatusForbidden, fmt.Sprintf("这一版原件里有 %d 处敏感信息（文字版已打码），只有运维及以上角色能查看原件", f.Masked))
		return nil, false
	}
	return f, true
}

// getKBVersionFileInfo GET /knowledge/documents/:id/versions/:no/file/info（原件的类型、大小，预览前先看能不能看）
func (h *Handlers) getKBVersionFileInfo(c *gin.Context) {
	f, ok := h.kbVersionFile(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, f)
}

// getKBVersionFile GET /knowledge/documents/:id/versions/:no/file（原件内容；?download=1 时下载，并记操作日志）
func (h *Handlers) getKBVersionFile(c *gin.Context) {
	f, ok := h.kbVersionFile(c)
	if !ok {
		return
	}
	name := f.SourceName
	if name == "" {
		name = f.Title
	}
	download := c.Query("download") == "1"
	if download {
		h.audit(c, "knowledge.file.download", "kb_document", strconv.Itoa(int(f.DocumentID)),
			fmt.Sprintf("下载文档《%s》第 %d 版的原件 %s", f.Title, f.VersionNo, path.Base(name)), nil)
	}
	serveStoredFile(c, storedFile{Name: name, SHA256: f.SHA256, Kind: f.Kind, MIME: f.MIME, Size: f.Size, Download: download},
		func(w io.Writer) error { return h.Knowledge.WriteFile(c.Request.Context(), f.SHA256, w) })
}

// getKBVersionSheet GET /knowledge/documents/:id/versions/:no/sheet?sheet=&first=&limit=（Excel 原件的一屏，预览画表格用）
func (h *Handlers) getKBVersionSheet(c *gin.Context) {
	f, ok := h.kbVersionFile(c)
	if !ok {
		return
	}
	sheet, first, limit := sheetParams(c)
	view, err := h.Knowledge.SheetView(c.Request.Context(), f, sheet, first, limit)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// getKBVersionDiagram GET /knowledge/documents/:id/versions/:no/diagram?page=（draw.io / Visio 原件一页的简图，预览用）
func (h *Handlers) getKBVersionDiagram(c *gin.Context) {
	f, ok := h.kbVersionFile(c)
	if !ok {
		return
	}
	page, _ := strconv.Atoi(c.Query("page"))
	view, err := h.Knowledge.DiagramView(c.Request.Context(), f, page)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// restoreKBVersion POST /knowledge/documents/:id/versions/:no/restore（用旧版本的内容新建一个版本）
func (h *Handlers) restoreKBVersion(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	no, ok := versionNoParam(c)
	if !ok {
		return
	}
	res, err := h.Knowledge.RestoreVersion(c.Request.Context(), id, no, actorOf(c))
	if err != nil {
		knowledgeError(c, err)
		return
	}
	if !res.Unchanged {
		h.audit(c, "knowledge.version.restore", "kb_document", strconv.Itoa(int(id)),
			fmt.Sprintf("把文档《%s》恢复到第 %d 版的内容（保存为第 %d 版）", res.Document.Title, no, res.Version.VersionNo), nil)
	}
	c.JSON(http.StatusOK, res)
}

// listKBTrash GET /knowledge/trash?project_id=&environment=（每个库一个回收站）
func (h *Handlers) listKBTrash(c *gin.Context) {
	lib, ok := libraryQuery(c)
	if !ok {
		return
	}
	items, err := h.Knowledge.ListTrash(c.Request.Context(), lib)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// ---- 检索、引用状态 ----

type searchRequest struct {
	ProjectID   string   `json:"project_id"`
	Environment string   `json:"environment"`
	Service     string   `json:"service"`
	Query       string   `json:"query"`
	TopK        int      `json:"top_k"`
	Mode        rag.Mode `json:"mode"`
}

// searchKB POST /knowledge/search（页面上“试试检索”，和 Agent 用的是同一个检索）
func (h *Handlers) searchKB(c *gin.Context) {
	var req searchRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.ProjectID == "" {
		errorJSON(c, http.StatusBadRequest, "需要 project_id 和 query")
		return
	}
	res, err := h.Knowledge.Search(c.Request.Context(), rag.Query{
		ProjectID: req.ProjectID, Environment: req.Environment, Service: req.Service,
		Text: req.Query, TopK: req.TopK, Mode: req.Mode,
	})
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

// citationStatus POST /knowledge/citations {document_ids}：旧答复的来源卡片用它提示“文档已更新 / 已删除”。
func (h *Handlers) citationStatus(c *gin.Context) {
	var req struct {
		DocumentIDs []uint `json:"document_ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || len(req.DocumentIDs) > 200 {
		errorJSON(c, http.StatusBadRequest, "需要 document_ids（最多 200 个）")
		return
	}
	states, err := h.Knowledge.CitationStatus(c.Request.Context(), req.DocumentIDs)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"documents": states})
}

// ---- 设定 › 知识库 ----

// getKBSettings GET /knowledge/settings
func (h *Handlers) getKBSettings(c *gin.Context) {
	view, err := h.Knowledge.Settings(c.Request.Context())
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// testKBEmbedding POST /knowledge/settings/embedding/test
func (h *Handlers) testKBEmbedding(c *gin.Context) {
	var req rag.EmbeddingInput
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	res, err := h.Knowledge.TestEmbedding(c.Request.Context(), req)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

// saveKBEmbedding PUT /knowledge/settings/embedding（换模型或维度时后台重建全部向量）
func (h *Handlers) saveKBEmbedding(c *gin.Context) {
	var req rag.EmbeddingInput
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	res, err := h.Knowledge.SaveEmbedding(c.Request.Context(), req, actorOf(c))
	if err != nil {
		knowledgeError(c, err)
		return
	}
	summary := fmt.Sprintf("知识库向量模型改为 %s（%d 维）", res.Generation.Model, res.Generation.Dims)
	if res.Rebuild {
		summary += "，后台重建全部向量"
	}
	h.audit(c, "knowledge.embedding.save", "kb_generation", strconv.Itoa(int(res.Generation.ID)), summary,
		gin.H{"provider": res.Generation.Provider, "base_url": res.Generation.BaseURL, "model": res.Generation.Model, "dims": res.Generation.Dims})
	c.JSON(http.StatusOK, res)
}

// disableKBEmbedding DELETE /knowledge/settings/embedding（只用关键词检索）
func (h *Handlers) disableKBEmbedding(c *gin.Context) {
	if err := h.Knowledge.DisableEmbedding(c.Request.Context()); err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"disabled": true})
}

// testKBRerank POST /knowledge/settings/rerank/test
func (h *Handlers) testKBRerank(c *gin.Context) {
	var req rag.RerankInput
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	if err := h.Knowledge.TestRerank(c.Request.Context(), req); err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// saveKBRerank PUT /knowledge/settings/rerank
func (h *Handlers) saveKBRerank(c *gin.Context) {
	var req rag.RerankInput
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	if err := h.Knowledge.SaveRerank(c.Request.Context(), req, actorOf(c)); err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// testKBVision POST /knowledge/settings/vision/test（用一张带随机数字的图片测试）
func (h *Handlers) testKBVision(c *gin.Context) {
	var req rag.VisionInput
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	res, err := h.Knowledge.TestVision(c.Request.Context(), req)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

// saveKBVision PUT /knowledge/settings/vision（clear=true 表示不用图片理解模型）
func (h *Handlers) saveKBVision(c *gin.Context) {
	var req rag.VisionInput
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	view, err := h.Knowledge.SaveVision(c.Request.Context(), req, actorOf(c))
	if err != nil {
		knowledgeError(c, err)
		return
	}
	summary := "关闭知识库图片理解模型"
	if !req.Clear {
		summary = fmt.Sprintf("知识库图片理解模型改为 %s · %s（图片会发送给 %s）", view.Vendor, view.Model, view.Vendor)
	}
	h.audit(c, "knowledge.vision.save", "kb_settings", "vision", summary,
		gin.H{"provider": view.Provider, "base_url": view.BaseURL, "model": view.Model})
	c.JSON(http.StatusOK, view)
}

// describeKBImages POST /knowledge/settings/vision/describe-existing（把已有文档里的图片排上识别）
func (h *Handlers) describeKBImages(c *gin.Context) {
	n, err := h.Knowledge.DescribeExisting(c.Request.Context())
	if err != nil {
		knowledgeError(c, err)
		return
	}
	h.audit(c, "knowledge.vision.describe_existing", "kb_settings", "vision",
		fmt.Sprintf("识别已有文档里的图片：排上 %d 篇", n), nil)
	c.JSON(http.StatusAccepted, gin.H{"documents": n})
}

// saveKBRetrieval PUT /knowledge/settings/retrieval
func (h *Handlers) saveKBRetrieval(c *gin.Context) {
	var req rag.RetrievalSettings
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	saved, err := h.Knowledge.SaveRetrieval(c.Request.Context(), req, actorOf(c))
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, saved)
}

// ---- 检索评估 ----

// listKBEvalCases GET /knowledge/eval-cases?project_id=&environment=
func (h *Handlers) listKBEvalCases(c *gin.Context) {
	lib, ok := libraryQuery(c)
	if !ok {
		return
	}
	cases, err := h.Knowledge.ListEvalCases(c.Request.Context(), lib)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"cases": cases})
}

// createKBEvalCase POST /knowledge/eval-cases
func (h *Handlers) createKBEvalCase(c *gin.Context) {
	var req rag.EvalCaseInput
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	ec, err := h.Knowledge.CreateEvalCase(c.Request.Context(), req, actorOf(c))
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, ec)
}

// updateKBEvalCase PUT /knowledge/eval-cases/:id
func (h *Handlers) updateKBEvalCase(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req rag.EvalCaseInput
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	ec, err := h.Knowledge.UpdateEvalCase(c.Request.Context(), id, req)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, ec)
}

// deleteKBEvalCase DELETE /knowledge/eval-cases/:id
func (h *Handlers) deleteKBEvalCase(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	if err := h.Knowledge.DeleteEvalCase(c.Request.Context(), id); err != nil {
		knowledgeError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// runKBEval POST /knowledge/eval/run?project_id=&environment=
func (h *Handlers) runKBEval(c *gin.Context) {
	lib, ok := libraryQuery(c)
	if !ok {
		return
	}
	report, err := h.Knowledge.RunEval(c.Request.Context(), lib)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	c.JSON(http.StatusOK, report)
}
