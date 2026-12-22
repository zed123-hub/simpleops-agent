package httpapi

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/runsettings"
)

// getRunSettings 返回同时回答上限、自动重试次数和现在的排队情况。GET /api/v1/settings/runtime
func (h *Handlers) getRunSettings(c *gin.Context) {
	if h.RunSettings == nil {
		errorJSON(c, http.StatusNotFound, "没有提供运行设置")
		return
	}
	c.JSON(http.StatusOK, h.RunSettings.View())
}

// onOff 写成操作日志里的“开/关”。
func onOff(on bool) string {
	if on {
		return "开"
	}
	return "关"
}

// subAgentsText 写成操作日志里的“同时最多几个子 Agent”（0 是默认 6）。
func subAgentsText(n int) string {
	if n == 0 {
		return fmt.Sprintf("%d（默认）", runsettings.MaxSubAgents)
	}
	return fmt.Sprint(n)
}

// saveRunSettings 保存并立即生效，记操作日志。PUT /api/v1/settings/runtime
func (h *Handlers) saveRunSettings(c *gin.Context) {
	if h.RunSettings == nil {
		errorJSON(c, http.StatusNotFound, "没有提供运行设置")
		return
	}
	var req runsettings.Values
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "需要 max_concurrent_turns 和 model_retries（整数）")
		return
	}
	before := h.RunSettings.Current()
	view, err := h.RunSettings.Save(c.Request.Context(), req, actorOf(c))
	if errors.Is(err, runsettings.ErrInvalid) {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	h.audit(c, "settings.runtime.update", "settings", "runtime",
		fmt.Sprintf("同时回答上限 %d → %d，自动重试 %d → %d 次；派子 Agent %s → %s，同时最多 %s → %s 个；复核 %s → %s",
			before.MaxConcurrentTurns, req.MaxConcurrentTurns, before.ModelRetries, req.ModelRetries,
			onOff(!before.TeamOff), onOff(!req.TeamOff), subAgentsText(before.MaxSubAgents), subAgentsText(req.MaxSubAgents),
			onOff(!before.ReviewOff), onOff(!req.ReviewOff)), nil)
	c.JSON(http.StatusOK, view)
}
