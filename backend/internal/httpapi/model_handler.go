package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/llm"
	"github.com/zed123-hub/simpleops-agent/internal/usage"
)

// 本文件是“设定 › 模型”和“设定 › 用量”的接口：可以配置多个模型（各自的厂商、版本、API Key），
// 其中一个是默认模型；每个会话可以选自己的模型（见 updateConversation 的 model_id）。
// API Key 只进不出：保存时加密存进数据库，任何接口都不会返回它。

// listProviders 返回内置的模型厂商目录。GET /api/v1/model/providers
func (h *Handlers) listProviders(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"providers": llm.Providers()})
}

// listModelProfiles 返回配置好的全部模型（不含 key）。GET /api/v1/model/profiles
func (h *Handlers) listModelProfiles(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"profiles": h.Models.List()})
}

// createModelProfile 测试并新增一个模型。POST /api/v1/model/profiles
func (h *Handlers) createModelProfile(c *gin.Context) {
	var req llm.Request
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误")
		return
	}
	view, err := h.Models.Create(c.Request.Context(), req)
	if err != nil {
		modelError(c, err)
		return
	}
	c.JSON(http.StatusCreated, view)
}

// updateModelProfile 测试并修改一个模型，立即生效。PUT /api/v1/model/profiles/:id
func (h *Handlers) updateModelProfile(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req llm.Request
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误")
		return
	}
	view, err := h.Models.Update(c.Request.Context(), id, req)
	if err != nil {
		modelError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// deleteModelProfile 删除一个模型；选了它的会话改回跟随默认模型。DELETE /api/v1/model/profiles/:id?new_default=3
// 删的是默认模型时要带 new_default（删除后用哪个当默认），不带返回 409，由页面让人选。
func (h *Handlers) deleteModelProfile(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	newDefault, err := strconv.ParseUint(c.DefaultQuery("new_default", "0"), 10, 32)
	if err != nil {
		errorJSON(c, http.StatusBadRequest, "new_default 应为模型编号")
		return
	}
	ctx := c.Request.Context()
	if err := h.Models.Delete(ctx, id, uint(newDefault)); err != nil {
		modelError(c, err)
		return
	}
	if err := h.Chat.ForgetModel(ctx, id); err != nil {
		errorJSON(c, http.StatusInternalServerError, "模型已删除，但清理会话上的选择失败："+err.Error())
		return
	}
	c.Status(http.StatusNoContent)
}

// setDefaultModel 把一个模型设为默认。PUT /api/v1/model/profiles/:id/default
func (h *Handlers) setDefaultModel(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	if err := h.Models.SetDefault(c.Request.Context(), id); err != nil {
		modelError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"profiles": h.Models.List()})
}

// setQueryModel 把一个模型设为查询模型（查的过程用它，写结论用默认模型或会话选的模型）。PUT /api/v1/model/profiles/:id/query
func (h *Handlers) setQueryModel(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	if err := h.Models.SetQuery(c.Request.Context(), id); err != nil {
		modelError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"profiles": h.Models.List()})
}

// clearQueryModel 取消查询模型，之后只用一个模型。DELETE /api/v1/model/query
func (h *Handlers) clearQueryModel(c *gin.Context) {
	if err := h.Models.ClearQuery(c.Request.Context()); err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"profiles": h.Models.List()})
}

// testModelSettings 用提交的设置调用一次模型，不保存。POST /api/v1/model/test
func (h *Handlers) testModelSettings(c *gin.Context) {
	var req llm.Request
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误")
		return
	}
	c.JSON(http.StatusOK, h.Models.Test(c.Request.Context(), req))
}

// listRemoteModels 获取可以选的模型版本：先问厂商，取不到再读公开模型目录（见 llm/model_list.go）。
// POST /api/v1/model/models。用 POST 是因为请求里可能带着 key，不能放进网址。
func (h *Handlers) listRemoteModels(c *gin.Context) {
	var req llm.Request
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误")
		return
	}
	list, err := h.Models.ListModels(c.Request.Context(), req)
	if err != nil {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	c.JSON(http.StatusOK, list)
}

// modelError 把模型服务的错误转成 HTTP 状态码。
func modelError(c *gin.Context, err error) {
	if errors.Is(err, llm.ErrNotFound) {
		errorJSON(c, http.StatusNotFound, err.Error())
		return
	}
	if errors.Is(err, llm.ErrNeedDefault) {
		errorJSON(c, http.StatusConflict, err.Error())
		return
	}
	errorJSON(c, http.StatusBadRequest, err.Error())
}

// getUsage 按模型汇总 token 用量。GET /api/v1/usage?from=…&to=…
// from、to 是 RFC 3339 时间（由页面按浏览器所在时区算好，例如“今天 0 点”），都可以不传，表示不限。
func (h *Handlers) getUsage(c *gin.Context) {
	if h.Usage == nil {
		errorJSON(c, http.StatusNotFound, "没有启用用量统计")
		return
	}
	from, ok := timeQuery(c, "from")
	if !ok {
		return
	}
	to, ok := timeQuery(c, "to")
	if !ok {
		return
	}
	summary, err := h.Usage.Summarize(c.Request.Context(), from, to)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, usage.ErrInvalidRange) {
			status = http.StatusBadRequest
		}
		errorJSON(c, status, err.Error())
		return
	}
	c.JSON(http.StatusOK, summary)
}

// getUsageTimeline 按模型、按小时 / 天 / 周 / 月统计 token 用量。
// GET /api/v1/usage/timeline?from=…&to=…&bucket=hour|day|week|month&tz=Asia/Tokyo
// tz 是浏览器所在的时区，决定“一天”从几点算起；不传按 UTC。按小时必须给 from，且最多 31 天。
func (h *Handlers) getUsageTimeline(c *gin.Context) {
	if h.Usage == nil {
		errorJSON(c, http.StatusNotFound, "没有启用用量统计")
		return
	}
	from, ok := timeQuery(c, "from")
	if !ok {
		return
	}
	to, ok := timeQuery(c, "to")
	if !ok {
		return
	}
	bucket := usage.Bucket(c.DefaultQuery("bucket", string(usage.BucketDay)))
	series, err := h.Usage.Timeline(c.Request.Context(), from, to, bucket, c.Query("tz"))
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, usage.ErrInvalidRange) || errors.Is(err, usage.ErrInvalidBucket) ||
			errors.Is(err, usage.ErrInvalidTimezone) || errors.Is(err, usage.ErrHourRangeTooLong) {
			status = http.StatusBadRequest
		}
		errorJSON(c, status, err.Error())
		return
	}
	c.JSON(http.StatusOK, series)
}

// timeQuery 读取一个可选的 RFC 3339 时间参数。
func timeQuery(c *gin.Context, name string) (*time.Time, bool) {
	raw := c.Query(name)
	if raw == "" {
		return nil, true
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		errorJSON(c, http.StatusBadRequest, name+" 必须是 RFC 3339 时间，例如 2026-12-08T00:00:00+09:00")
		return nil, false
	}
	return &t, true
}
