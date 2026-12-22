package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// createConversationRequest 是新建会话的请求体。
type createConversationRequest struct {
	ProjectID   string `json:"project_id" binding:"required"`
	Environment string `json:"environment" binding:"required"`
	Title       string `json:"title"`
}

// createConversation 新建会话。POST /api/v1/conversations
func (h *Handlers) createConversation(c *gin.Context) {
	var req createConversationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "需要 project_id 和 environment")
		return
	}
	scope := inventory.Scope{ProjectID: req.ProjectID, Environment: req.Environment}
	conv, err := h.Chat.CreateConversation(c.Request.Context(), chatActor(c), scope, req.Title)
	if err != nil {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	c.JSON(http.StatusCreated, conv)
}

// listConversations 列出自己的会话。GET /api/v1/conversations?project_id=demo&environment=dev
func (h *Handlers) listConversations(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok {
		return
	}
	list, err := h.Chat.ListConversations(c.Request.Context(), chatActor(c), scope)
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"conversations": list})
}

// listMessages 返回会话的历史消息、记忆摘要和进行中的回答。GET /api/v1/conversations/:id/messages
func (h *Handlers) listMessages(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	transcript, err := h.Chat.ListMessages(c.Request.Context(), chatActor(c), id)
	if err != nil {
		chatError(c, err)
		return
	}
	c.JSON(http.StatusOK, transcript)
}

// updateConversationRequest 是修改会话的请求体，字段都可选：
//
//	{"title": "新标题"}       改名
//	{"folder_id": 3}         移到文件夹 3；{"folder_id": 0} 移出文件夹
//	{"model_id": 2}          之后的提问用模型 2；{"model_id": 0} 跟随默认模型
type updateConversationRequest struct {
	Title    *string `json:"title"`
	FolderID *uint   `json:"folder_id"`
	ModelID  *uint   `json:"model_id"`
}

// updateConversation 改名、移动会话，或换会话用的模型。PATCH /api/v1/conversations/:id
func (h *Handlers) updateConversation(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req updateConversationRequest
	if err := c.ShouldBindJSON(&req); err != nil || (req.Title == nil && req.FolderID == nil && req.ModelID == nil) {
		errorJSON(c, http.StatusBadRequest, "需要 title、folder_id 或 model_id")
		return
	}
	ctx := c.Request.Context()
	if req.ModelID != nil && *req.ModelID != 0 {
		if err := h.Models.Usable(*req.ModelID); err != nil {
			modelError(c, err)
			return
		}
	}
	var conv *chat.Conversation
	var err error
	if req.Title != nil {
		if conv, err = h.Chat.RenameConversation(ctx, chatActor(c), id, *req.Title); err != nil {
			chatError(c, err)
			return
		}
	}
	if req.FolderID != nil {
		if conv, err = h.Chat.MoveConversation(ctx, chatActor(c), id, *req.FolderID); err != nil {
			chatError(c, err)
			return
		}
	}
	if req.ModelID != nil {
		if conv, err = h.Chat.SetConversationModel(ctx, chatActor(c), id, *req.ModelID); err != nil {
			chatError(c, err)
			return
		}
	}
	c.JSON(http.StatusOK, conv)
}

// deleteConversation 删除会话和它的全部消息。DELETE /api/v1/conversations/:id
func (h *Handlers) deleteConversation(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	if err := h.Chat.DeleteConversation(c.Request.Context(), chatActor(c), id); err != nil {
		chatError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// folderRequest 是新建或修改文件夹的请求体。
type folderRequest struct {
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	Name        string `json:"name"`
}

// listFolders 列出文件夹。GET /api/v1/folders?project_id=demo&environment=dev
func (h *Handlers) listFolders(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok {
		return
	}
	list, err := h.Chat.ListFolders(c.Request.Context(), chatActor(c), scope)
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"folders": list})
}

// createFolder 新建文件夹。POST /api/v1/folders
func (h *Handlers) createFolder(c *gin.Context) {
	var req folderRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.ProjectID == "" || req.Environment == "" {
		errorJSON(c, http.StatusBadRequest, "需要 project_id、environment 和 name")
		return
	}
	scope := inventory.Scope{ProjectID: req.ProjectID, Environment: req.Environment}
	folder, err := h.Chat.CreateFolder(c.Request.Context(), chatActor(c), scope, req.Name)
	if err != nil {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	c.JSON(http.StatusCreated, folder)
}

// renameFolder 修改文件夹名。PATCH /api/v1/folders/:id
func (h *Handlers) renameFolder(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req folderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "需要 name")
		return
	}
	folder, err := h.Chat.RenameFolder(c.Request.Context(), chatActor(c), id, req.Name)
	if err != nil {
		chatError(c, err)
		return
	}
	c.JSON(http.StatusOK, folder)
}

// deleteFolder 删除文件夹，里面的会话回到“未归类”。DELETE /api/v1/folders/:id
func (h *Handlers) deleteFolder(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	if err := h.Chat.DeleteFolder(c.Request.Context(), chatActor(c), id); err != nil {
		chatError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// chatError 把对话服务的错误转成合适的 HTTP 状态码。
// 会话正在回答（409）、回答在别的实例上（409）、没有进行中的回答（404）、不是提问人（403 not_asker）时带上 code，页面据此给出提示或改为定时刷新。
func chatError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, chat.ErrNotFound), errors.Is(err, chat.ErrFolderNotFound):
		errorJSON(c, http.StatusNotFound, err.Error())
	case errors.Is(err, chat.ErrNoTurn):
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": err.Error(), "code": "no_turn"})
	case errors.Is(err, chat.ErrTurnRunning):
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "turn_running"})
	case errors.Is(err, chat.ErrTurnElsewhere):
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "turn_elsewhere"})
	case errors.Is(err, chat.ErrLiveForbidden):
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "not_asker"})
	case errors.Is(err, chat.ErrStopForbidden), errors.Is(err, chat.ErrTeamOff):
		errorJSON(c, http.StatusForbidden, err.Error())
	case errors.Is(err, chat.ErrTooManyPins), errors.Is(err, chat.ErrPinClosed):
		errorJSON(c, http.StatusConflict, err.Error())
	case errors.Is(err, chat.ErrNoLive):
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "no_live"})
	default:
		errorJSON(c, http.StatusBadRequest, err.Error())
	}
}

// chatActor 把登录信息转成对话服务的调用者：普通会话只有主人能用；
// 安装令牌（服务器脚本）和本机开发能看所有会话；运维及以上能停止自动调查发起的回答。
func chatActor(c *gin.Context) chat.Actor {
	p := principalOf(c)
	return chat.Actor{
		UserID:        p.UserID,
		Name:          actorOf(c),
		All:           p.Install || p.Dev,
		CanStopSystem: p.Role.Allows(access.RoleOperator),
		Language:      agent.NormalizeLanguage(c.GetHeader(LanguageHeader)),
	}
}

// LanguageHeader 是网页带上的界面语言（头像菜单里选的，例如 en）。提问时用它决定答复的语言；
// 中文界面不带这个头。后端自己的报错信息目前还是中文（见 docs/design/21）。
const LanguageHeader = "X-UI-Language"

// askRequest 是提问的请求体。attachment_ids 是先用 POST /attachments 传好的附件（每条最多 10 个）；
// 只发附件时 content 可以为空。
type askRequest struct {
	Content       string `json:"content"`
	AttachmentIDs []uint `json:"attachment_ids"`
	// ForceKnowledge：第一步必须检索知识库（答复下面的“查知识库再答”按钮）。
	ForceKnowledge bool `json:"force_knowledge"`
	// Continue：从上次到上限停下的进度接着查（阶段性答复下面的“接着查”按钮）。
	Continue bool `json:"continue"`
}

// askQuestion 提问，并以 SSE 流式返回进度和答复。POST /api/v1/conversations/:id/messages
//
// 回答在服务端后台进行：这个请求只是“开始回答 + 订阅进度”。浏览器断开（关页面、断网）不会中断回答，
// 回来时用 GET /conversations/:id/turn/events 重新订阅；停止用 POST /conversations/:id/turn/stop。
// 会话正在回答上一个问题时返回 409（code: turn_running）。
//
// 为什么用 POST 而不是浏览器自带的 EventSource？EventSource 只支持 GET、不能带请求体和令牌，
// 前端改用 fetch 读取流（见 frontend/src/api/sse.ts）。
func (h *Handlers) askQuestion(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	if h.DBSwitch.Switching() {
		errorJSON(c, http.StatusServiceUnavailable, "正在更换数据库地址，服务马上重启，请过一分钟再问")
		return
	}
	var req askRequest
	if err := c.ShouldBindJSON(&req); err != nil || (strings.TrimSpace(req.Content) == "" && len(req.AttachmentIDs) == 0) {
		errorJSON(c, http.StatusBadRequest, "问题不能为空")
		return
	}
	snapshot, events, unsubscribe, err := h.Chat.StartAndSubscribe(c.Request.Context(), chatActor(c), id, req.Content,
		chat.AskOptions{AttachmentIDs: req.AttachmentIDs, ForceKnowledge: req.ForceKnowledge, Continue: req.Continue})
	if err != nil {
		chatError(c, err)
		return
	}
	pushTurn(c, snapshot, events, unsubscribe)
}

// turnEvents 重新订阅进行中的回答：先补发到目前为止的全部进度，再接着推送。
// GET /api/v1/conversations/:id/turn/events（SSE）。没有进行中的回答返回 404（code: no_turn）。
func (h *Handlers) turnEvents(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	h.streamTurn(c, chatActor(c), id)
}

// keepAliveEvery 是 SSE 连接上发心跳注释的间隔：工具执行时可能很久没有事件，
// 发一行注释防止反向代理、浏览器把“空闲”的连接断开。
const keepAliveEvery = 20 * time.Second

// streamTurn 订阅回答并以 SSE 推送，直到回答结束或浏览器断开（断开只是不看了，回答照常进行）。
func (h *Handlers) streamTurn(c *gin.Context, actor chat.Actor, id uint) {
	snapshot, events, unsubscribe, err := h.Chat.Subscribe(c.Request.Context(), actor, id)
	if err != nil {
		chatError(c, err)
		return
	}
	pushTurn(c, snapshot, events, unsubscribe)
}

// pushTurn 先补发到目前为止的进度，再接着推送新事件。
func pushTurn(c *gin.Context, snapshot []event.Event, events <-chan event.Event, unsubscribe func()) {
	defer unsubscribe()
	stream := startSSE(c)
	for _, e := range snapshot {
		stream.send(e)
	}
	ticker := time.NewTicker(keepAliveEvery)
	defer ticker.Stop()
	for {
		select {
		case e, ok := <-events:
			if !ok {
				return // 回答结束（done 已经推送过），或者这个连接积压太多被断开（页面会重新订阅）
			}
			stream.send(e)
		case <-ticker.C:
			stream.comment("keep-alive")
		case <-c.Request.Context().Done():
			return
		}
	}
}

// getTurn 查看会话里进行中的回答。GET /api/v1/conversations/:id/turn，没有时返回 {"turn": null}。
func (h *Handlers) getTurn(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	state, err := h.Chat.CurrentTurn(c.Request.Context(), chatActor(c), id)
	if err != nil {
		chatError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"turn": state})
}

// stopTurn 停止会话里进行中的回答（只能停自己问的；自动调查发起的，运维及以上可以停）。
// POST /api/v1/conversations/:id/turn/stop。停止后订阅者会照常收到 done（带“已手动停止”的答复）。
func (h *Handlers) stopTurn(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	if err := h.Chat.Stop(c.Request.Context(), chatActor(c), id); err != nil {
		chatError(c, err)
		return
	}
	c.Status(http.StatusAccepted)
}

// scopeFromQuery 从查询参数读取项目和环境，缺少时直接返回 400。
func scopeFromQuery(c *gin.Context) (inventory.Scope, bool) {
	scope := inventory.Scope{ProjectID: c.Query("project_id"), Environment: c.Query("environment")}
	if scope.ProjectID == "" || scope.Environment == "" {
		errorJSON(c, http.StatusBadRequest, "需要查询参数 project_id 和 environment")
		return scope, false
	}
	return scope, true
}

// idParam 读取路径里的数字 ID。
func idParam(c *gin.Context) (uint, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		errorJSON(c, http.StatusBadRequest, "ID 必须是正整数")
		return 0, false
	}
	return uint(id), true
}
