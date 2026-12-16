package httpapi

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/chatvision"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/knowledge"
)

// Agent 这一侧和知识库有关的接口（Agent 不自带知识库）：
//   - 设定 › 知识库：接自家知识库平台（地址 + 接口令牌），测试、保存、断开；
//   - 侧栏“知识库”跳到知识库平台（接了才显示）；
//   - 来源预览、开发助手选范本时读文档：浏览器照旧请求 /api/v1/knowledge/…（只读的那几个），
//     Agent 带着接口令牌转给知识库平台，浏览器不用另外登录知识库平台；
//   - 设定 › 模型 › 图片理解：聊天里发的图片交给哪个模型识别。

// getKnowledgeLink GET /knowledge/platform：接没接自家知识库、浏览器打开它的地址（侧栏“知识库”用）。
func (h *Handlers) getKnowledgeLink(c *gin.Context) {
	if h.Platform == nil || !h.Platform.Configured(c.Request.Context()) {
		c.JSON(http.StatusOK, gin.H{"configured": false})
		return
	}
	resp := gin.H{"configured": true}
	if info, err := h.Platform.Info(c.Request.Context()); err == nil {
		resp["public_url"], resp["version"] = info.PublicURL, info.Version
	} else {
		resp["error"] = err.Error()
	}
	c.JSON(http.StatusOK, resp)
}

func (h *Handlers) platformReady(c *gin.Context) bool {
	if h.Platform == nil {
		errorJSON(c, http.StatusNotFound, "这个程序没有知识库连接")
		return false
	}
	return true
}

func platformError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, knowledge.ErrInvalid):
		errorJSON(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, knowledge.ErrNotConfigured):
		errorJSON(c, http.StatusNotFound, err.Error())
	case errors.Is(err, knowledge.ErrNoEnvLibrary):
		errorJSON(c, http.StatusConflict, err.Error())
	default:
		errorJSON(c, http.StatusBadGateway, err.Error())
	}
}

// getKnowledgeSettings GET /settings/knowledge
func (h *Handlers) getKnowledgeSettings(c *gin.Context) {
	if !h.platformReady(c) {
		return
	}
	view, err := h.Platform.View(c.Request.Context())
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, view)
}

// testKnowledgeSettings POST /settings/knowledge/test {url, token}：试连，不保存。
func (h *Handlers) testKnowledgeSettings(c *gin.Context) {
	if !h.platformReady(c) {
		return
	}
	var req knowledge.Input
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	info, err := h.Platform.Test(c.Request.Context(), req)
	if err != nil {
		platformError(c, err)
		return
	}
	c.JSON(http.StatusOK, info)
}

// saveKnowledgeSettings PUT /settings/knowledge {url, token} 或 {clear: true}：试连通过才保存。
func (h *Handlers) saveKnowledgeSettings(c *gin.Context) {
	if !h.platformReady(c) {
		return
	}
	var req knowledge.Input
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	view, err := h.Platform.Save(c.Request.Context(), req, actorOf(c))
	if err != nil {
		platformError(c, err)
		return
	}
	summary := "断开 SimpleOps 知识库"
	if !req.Clear {
		summary = "接上 SimpleOps 知识库 " + view.URL
	}
	h.audit(c, "knowledge.platform.save", "settings", "knowledge", summary, gin.H{"url": view.URL})
	c.JSON(http.StatusOK, view)
}

// getKnowledgeBinding GET /knowledge/binding：自家知识库对应哪个项目、每个环境查哪个环境库（侧栏“知识库”页）。
// 还列出每个环境登记成知识库的别家 MCP（只读，在资源管理里管）。
func (h *Handlers) getKnowledgeBinding(c *gin.Context) {
	ctx := c.Request.Context()
	resp := gin.H{"configured": false, "targets": gin.H{}}
	if h.Platform != nil {
		b, err := h.Platform.Binding(ctx, h.Inventory.Scopes())
		if err != nil {
			errorJSON(c, http.StatusInternalServerError, err.Error())
			return
		}
		resp = gin.H{"configured": b.Configured, "public_url": b.PublicURL, "error": b.Error, "project": b.Project, "targets": b.Targets}
	}
	type thirdParty struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Tool string `json:"tool"`
	}
	others := map[string][]thirdParty{}
	for _, s := range h.Inventory.Scopes() {
		servers, err := h.Inventory.MCPServers(s.Scope)
		if err != nil {
			continue
		}
		for _, srv := range servers {
			if srv.Knowledge != nil && srv.Knowledge.SearchTool != "" {
				others[s.Environment] = append(others[s.Environment], thirdParty{ID: srv.ID, Name: srv.Name, Tool: srv.Knowledge.SearchTool})
			}
		}
	}
	resp["others"] = others
	c.JSON(http.StatusOK, resp)
}

// setKnowledgeLibrary PUT /knowledge/binding/library {environment, library}：管理员给一个环境选环境库
// （library 空 = 恢复默认的同 ID，"-" = 只查通用库）。
func (h *Handlers) setKnowledgeLibrary(c *gin.Context) {
	if !h.platformReady(c) {
		return
	}
	var req struct {
		Environment string `json:"environment"`
		Library     string `json:"library"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	if _, err := h.Inventory.Environment(inventory.Scope{ProjectID: h.onlyProjectID(), Environment: req.Environment}); err != nil {
		errorJSON(c, http.StatusBadRequest, fmt.Sprintf("没有环境 %q", req.Environment))
		return
	}
	if err := h.Platform.SetLibrary(c.Request.Context(), req.Environment, req.Library, actorOf(c)); err != nil {
		platformError(c, err)
		return
	}
	summary := fmt.Sprintf("环境 %s 查知识库的环境库改成 %s", req.Environment, req.Library)
	switch req.Library {
	case "":
		summary = fmt.Sprintf("环境 %s 查知识库恢复默认（同 ID 的环境库）", req.Environment)
	case knowledge.NoLibrary:
		summary = fmt.Sprintf("环境 %s 查知识库只查通用库", req.Environment)
	}
	h.audit(c, "knowledge.binding.library", "environment", req.Environment, summary, gin.H{"library": req.Library})
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// onlyProjectID 是这套 Agent 管的项目（一套 Agent 只管一个项目；以前留下几个时取第一个）。
func (h *Handlers) onlyProjectID() string {
	if projects := h.Inventory.Projects(); len(projects) > 0 {
		return projects[0].ID
	}
	return ""
}

// registerKnowledgeForward 注册转给知识库平台的只读接口（来源预览、开发助手选范本用）。
func (h *Handlers) registerKnowledgeForward(api *gin.RouterGroup) {
	for _, path := range []string{
		"/knowledge/folders",
		"/knowledge/documents",
		"/knowledge/documents/:id",
		"/knowledge/documents/:id/versions",
		"/knowledge/documents/:id/versions/:no",
		"/knowledge/documents/:id/versions/:no/file",
		"/knowledge/documents/:id/versions/:no/file/info",
		"/knowledge/documents/:id/versions/:no/sheet",
		"/knowledge/documents/:id/versions/:no/diagram",
	} {
		api.GET(path, h.forwardKnowledge)
	}
	// 引用状态（来源卡片上“已更新 / 已删除 / 可能过期”）：只读，但参数放在请求体里。
	api.POST("/knowledge/citations", h.forwardKnowledge)
}

// 转回浏览器的回答头。CSP 和 nosniff 一定要带上：原件（比如 SVG 图片）是从 Agent 的地址发出去的，
// 少了知识库平台给的 sandbox，浏览器会把它当 Agent 自己的页面执行。
var forwardHeaders = []string{"Content-Type", "Content-Length", "Content-Disposition", "Cache-Control", "Last-Modified", "ETag",
	"Content-Security-Policy", "X-Content-Type-Options"}

// forwardDefaultCSP 知识库平台没给 CSP 时的兜底（接口回答本来就不需要执行任何东西）。
const forwardDefaultCSP = "sandbox; default-src 'none'"

// forwardKnowledge 把请求原样转给知识库平台（带 Agent 的接口令牌），回答原样转回浏览器。
func (h *Handlers) forwardKnowledge(c *gin.Context) {
	if h.Platform == nil || !h.Platform.Configured(c.Request.Context()) {
		errorJSON(c, http.StatusNotFound, "还没有接 SimpleOps 知识库：管理员在“设定 › 知识库”里接上以后才能打开知识库里的文档")
		return
	}
	// 路径里的文档号、版本号只能是数字：防止拼出 “..” 之类的路径转到知识库平台别的接口上。
	for _, name := range []string{"id", "no"} {
		if v := c.Param(name); v != "" {
			if _, err := strconv.ParseUint(v, 10, 64); err != nil {
				errorJSON(c, http.StatusBadRequest, "文档号或版本号不对")
				return
			}
		}
	}
	var body io.Reader
	if c.Request.Method == http.MethodPost {
		body = io.LimitReader(c.Request.Body, 1<<20)
	}
	target := c.Request.URL.Path
	query := c.Request.URL.Query()
	if project := query.Get("project_id"); project != "" {
		// 页面按 Agent 的项目环境问（开发助手选范本），换成知识库平台上对应的项目和环境库
		kbProject, kbEnv, ok := h.Platform.MapLibrary(c.Request.Context(), project, query.Get("environment"))
		if !ok {
			platformError(c, knowledge.ErrNoEnvLibrary)
			return
		}
		query.Set("project_id", kbProject)
		query.Set("environment", kbEnv)
	}
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	resp, err := h.Platform.Forward(c.Request.Context(), c.Request.Method, target, body, c.GetHeader("Content-Type"))
	if err != nil {
		platformError(c, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		// 知识库平台不认 Agent 的令牌：不能原样转 401（浏览器会以为是自己的登录过期了，跳回登录页）。
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		errorJSON(c, http.StatusBadGateway, fmt.Sprintf("知识库平台拒绝了 Agent 的令牌（HTTP %d %s），请管理员在“设定 › 知识库”里换一个",
			resp.StatusCode, strings.TrimSpace(string(raw))))
		return
	}
	for _, name := range forwardHeaders {
		if v := resp.Header.Get(name); v != "" {
			c.Header(name, v)
		}
	}
	if resp.Header.Get("Content-Security-Policy") == "" {
		c.Header("Content-Security-Policy", forwardDefaultCSP)
	}
	c.Header("X-Content-Type-Options", "nosniff")
	c.Status(resp.StatusCode)
	_, _ = io.Copy(c.Writer, resp.Body)
}

// ---- 聊天图片理解模型（设定 › 模型）----

func (h *Handlers) visionReady(c *gin.Context) bool {
	if h.ChatVision == nil {
		errorJSON(c, http.StatusNotFound, "这个程序不识别聊天图片")
		return false
	}
	return true
}

func visionError(c *gin.Context, err error) {
	if errors.Is(err, chatvision.ErrInvalid) {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	errorJSON(c, http.StatusBadRequest, err.Error())
}

// getChatVision GET /settings/vision
func (h *Handlers) getChatVision(c *gin.Context) {
	if !h.visionReady(c) {
		return
	}
	view, err := h.ChatVision.View(c.Request.Context())
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, view)
}

// testChatVision POST /settings/vision/test：用测试图片真实调用一次。
func (h *Handlers) testChatVision(c *gin.Context) {
	if !h.visionReady(c) {
		return
	}
	var req chatvision.Input
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	res, err := h.ChatVision.Test(c.Request.Context(), req)
	if err != nil {
		visionError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

// saveChatVision PUT /settings/vision（clear=true 表示不用图片理解模型，聊天里不收图片）
func (h *Handlers) saveChatVision(c *gin.Context) {
	if !h.visionReady(c) {
		return
	}
	var req chatvision.Input
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	view, err := h.ChatVision.Save(c.Request.Context(), req, actorOf(c))
	if err != nil {
		visionError(c, err)
		return
	}
	summary := "关闭聊天图片理解模型"
	if !req.Clear {
		summary = fmt.Sprintf("聊天图片理解模型改为 %s · %s（图片会发送给 %s）", view.Vendor, view.Model, view.Vendor)
	}
	h.audit(c, "vision.save", "settings", "chat_vision", summary, gin.H{"provider": view.Provider, "base_url": view.BaseURL, "model": view.Model})
	c.JSON(http.StatusOK, view)
}
