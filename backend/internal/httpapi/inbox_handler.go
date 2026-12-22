package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/notify"
)

// 网页提醒（侧栏的铃铛，docs/design/30-任务通知与网页提醒.md）：任务结果、故障消息发到内置渠道“网页提醒”后，
// 所有登录的人都能在铃铛里看到；自己在故障、任务运行页里问的答完了而人不在，只有自己看得到。读没读过按人记（登录的用户名）。页面每隔一会儿问一次 /inbox/status，
// 未读数变了、来了新消息再拉列表。

// inboxUser 是记已读用的“谁”：登录的用户名（本机开发时是“本机开发”）。
func inboxUser(c *gin.Context) string { return principalOf(c).Name }

// listInbox 返回一页网页提醒（最新的在前）和未读数。GET /api/v1/inbox?before=<编号>&limit=30
func (h *Handlers) listInbox(c *gin.Context) {
	if !h.notifyReady(c) {
		return
	}
	before, _ := strconv.ParseUint(c.Query("before"), 10, 64)
	limit, _ := strconv.Atoi(c.Query("limit"))
	page, err := h.Notify.Inbox(c.Request.Context(), inboxUser(c), uint(before), limit)
	if err != nil {
		inboxError(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}

// inboxStatus 返回未读数和最新一条的编号（很轻，页面定时问）。GET /api/v1/inbox/status
func (h *Handlers) inboxStatus(c *gin.Context) {
	if !h.notifyReady(c) {
		return
	}
	st, err := h.Notify.InboxStatus(c.Request.Context(), inboxUser(c))
	if err != nil {
		inboxError(c, err)
		return
	}
	c.JSON(http.StatusOK, st)
}

// markInboxRead 标成已读：{"ids": [3, 5]} 标这几条，{"all": true} 全部标为已读。返回剩下的未读数。
// 已读只是每个人自己的查看状态，不算修改配置，不记操作日志。POST /api/v1/inbox/read
func (h *Handlers) markInboxRead(c *gin.Context) {
	var req struct {
		IDs []uint `json:"ids"`
		All bool   `json:"all"`
	}
	if !h.notifyReady(c) || !bindJSON(c, &req) {
		return
	}
	ctx, user := c.Request.Context(), inboxUser(c)
	var unread int64
	var err error
	if req.All {
		if err = h.Notify.MarkInboxAllRead(ctx, user); err == nil {
			unread = 0
		}
	} else {
		unread, err = h.Notify.MarkInboxRead(ctx, user, req.IDs)
	}
	if err != nil {
		inboxError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"unread": unread})
}

func inboxError(c *gin.Context, err error) {
	if errors.Is(err, notify.ErrNoUser) {
		errorJSON(c, http.StatusForbidden, err.Error())
		return
	}
	notifyError(c, err)
}
