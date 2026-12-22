package httpapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// 本文件是“回答途中还能说话”、运行记录和子 Agent 名册的接口（chat/collab.go、chat/roster.go）：
// 插话、回答询问卡片、对子 Agent 说话、看运行记录、看名册、置顶。

type interjectRequest struct {
	Content string `json:"content"`
}

// interject 回答途中又说一句（补充、改口、“先不查这个”）。有卡片在等回答时也算回答了最早那张。
// POST /api/v1/conversations/:id/turn/interject。没有能插话的回答返回 409（code: no_live）。
func (h *Handlers) interject(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req interjectRequest
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Content) == "" {
		errorJSON(c, http.StatusBadRequest, "要说的话不能为空")
		return
	}
	msg, err := h.Chat.Interject(c.Request.Context(), chatActor(c), id, req.Content)
	if err != nil {
		chatError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"message": msg})
}

type answerCardRequest struct {
	// Option 是点的第几个选项（从 0 起）；打字回答时不传（或传 null），写 Text。
	Option *int   `json:"option"`
	Text   string `json:"text"`
}

// answerCard 回答主管发的询问卡片。POST /api/v1/conversations/:id/turn/cards/:card
func (h *Handlers) answerCard(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req answerCardRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "要写 option（第几个选项，从 0 起）或 text（打字回答）")
		return
	}
	option := -1
	if req.Option != nil {
		option = *req.Option
	}
	if option < 0 && strings.TrimSpace(req.Text) == "" {
		errorJSON(c, http.StatusBadRequest, "要点一个选项或者打字回答")
		return
	}
	msg, err := h.Chat.AnswerCard(c.Request.Context(), chatActor(c), id, c.Param("card"), option, req.Text)
	if err != nil {
		chatError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"message": msg})
}

type tellAgentRequest struct {
	// Agent 是本轮的子 Agent 编号（A1），或者之前问题里的引用（m42/A1，运行记录里的 ref）。
	Agent   string `json:"agent"`
	Content string `json:"content"`
}

// tellAgent 点进一个子 Agent 直接对它说话。回答还在跑时送到它那里（它交了报告就重启它）；
// 没在回答时开一轮新的回答、一开始就按上次的进度重启它（started=true，页面接着订阅进度）。
// POST /api/v1/conversations/:id/agents/tell
func (h *Handlers) tellAgent(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req tellAgentRequest
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Content) == "" || strings.TrimSpace(req.Agent) == "" {
		errorJSON(c, http.StatusBadRequest, "要写 agent（对哪个子 Agent）和 content（说什么）")
		return
	}
	if h.DBSwitch.Switching() {
		errorJSON(c, http.StatusServiceUnavailable, "正在更换数据库地址，服务马上重启，请过一分钟再说")
		return
	}
	note, started, err := h.Chat.TellAgent(c.Request.Context(), chatActor(c), id, req.Agent, req.Content)
	if err != nil {
		chatError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"note": note, "started": started})
}

// getTrace 返回一条答复的运行记录（谁派了谁、每次调用模型和工具、往来消息）。保留 30 天，过期返回 404。
// GET /api/v1/conversations/:id/messages/:mid/trace
func (h *Handlers) getTrace(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	mid, err := strconv.ParseUint(c.Param("mid"), 10, 64)
	if err != nil || mid == 0 {
		errorJSON(c, http.StatusBadRequest, "消息 ID 必须是正整数")
		return
	}
	trace, err := h.Chat.Trace(c.Request.Context(), chatActor(c), id, uint(mid))
	if err != nil {
		chatError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"trace": trace})
}

// listAgents 返回会话的子 Agent 名册：置顶的在前，其余最近的在前（最近 30 条派过子 Agent 的答复）。正在查的不在里面，从进度推送里看。
// GET /api/v1/conversations/:id/agents
func (h *Handlers) listAgents(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	roster, err := h.Chat.Roster(c.Request.Context(), chatActor(c), id)
	if err != nil {
		chatError(c, err)
		return
	}
	c.JSON(http.StatusOK, roster)
}

type pinAgentRequest struct {
	// Agent 是名册里的引用（m42/A1），或者正在回答的这一轮的编号（A1）。
	Agent  string `json:"agent"`
	Pinned *bool  `json:"pinned"`
}

// pinAgent 置顶、取消置顶会话里的一个子 Agent，返回改完的名册。
// PUT /api/v1/conversations/:id/agents/pin
func (h *Handlers) pinAgent(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req pinAgentRequest
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Agent) == "" || req.Pinned == nil {
		errorJSON(c, http.StatusBadRequest, "要写 agent（哪个子 Agent）和 pinned（true 置顶、false 取消）")
		return
	}
	roster, err := h.Chat.PinAgent(c.Request.Context(), chatActor(c), id, req.Agent, *req.Pinned)
	if err != nil {
		chatError(c, err)
		return
	}
	c.JSON(http.StatusOK, roster)
}
