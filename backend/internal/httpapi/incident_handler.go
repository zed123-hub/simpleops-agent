package httpapi

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/alerting"
	"github.com/zed123-hub/simpleops-agent/internal/incident"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/secretref"
)

// maxAlertBody 是一次告警推送的请求体上限（1 MB），足够容纳几百条告警。
const maxAlertBody = 1 << 20

// receiveAlerts 接收监控系统推送的告警。
// POST /api/v1/alerts/:project/:env/:source
//
// 这个接口不用网页登录，而是用告警来源自己的令牌（资源登记里的 token_ref）：
// 每个告警来源一个令牌，泄露了只影响这一个来源，也不会因此能登录网页。
// 令牌放在 Authorization: Bearer <令牌>；只能填用户名密码的系统，可以把令牌当密码用 Basic 认证。
func (h *Handlers) receiveAlerts(c *gin.Context) {
	scope := inventory.Scope{ProjectID: c.Param("project"), Environment: c.Param("env")}
	source, err := h.Inventory.AlertSource(scope, c.Param("source"))
	if err != nil {
		errorJSON(c, http.StatusNotFound, "没有这个告警来源，请先在资源登记里添加 alert_sources")
		return
	}
	if !h.alertTokenValid(c, source) {
		errorJSON(c, http.StatusUnauthorized, "告警来源令牌无效")
		return
	}

	body, err := io.ReadAll(io.LimitReader(c.Request.Body, maxAlertBody+1))
	if err != nil {
		errorJSON(c, http.StatusBadRequest, "读取请求失败")
		return
	}
	if len(body) > maxAlertBody {
		errorJSON(c, http.StatusRequestEntityTooLarge, "请求太大（上限 1 MB）")
		return
	}
	alerts, err := alerting.Parse(source.Type, body)
	if err != nil {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	result, err := h.Incidents.Ingest(c.Request.Context(), scope, *source, alerts)
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	log.Printf("告警来源 %s：收到 %d 条，新建故障 %v，归并到 %v，更新 %v，忽略 %d",
		scope.ResourceRef(source.ID), result.Received, result.Created, result.Merged, result.Updated, result.Ignored)
	c.JSON(http.StatusAccepted, result)
}

// alertTokenValid 用固定时间比较请求里的令牌和登记的令牌。
func (h *Handlers) alertTokenValid(c *gin.Context, source *inventory.AlertSource) bool {
	expected, err := secretref.Resolve(source.TokenRef)
	if err != nil || expected == "" {
		log.Printf("告警来源 %s 的令牌读取失败：%v", source.ID, err)
		return false
	}
	given := ""
	if auth := c.GetHeader("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		given = strings.TrimPrefix(auth, "Bearer ")
	} else if _, password, ok := c.Request.BasicAuth(); ok {
		given = password
	}
	return given != "" && subtle.ConstantTimeCompare([]byte(given), []byte(strings.TrimSpace(expected))) == 1
}

// listIncidents 列出故障。GET /api/v1/incidents?project_id=demo&environment=dev&status=open&q=cpu&limit=100&offset=100
// total 是符合条件的一共有几条，incidents 是其中一页。
func (h *Handlers) listIncidents(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok {
		return
	}
	status := c.Query("status")
	if status != "" && status != incident.StatusOpen && status != incident.StatusResolved {
		errorJSON(c, http.StatusBadRequest, "status 只能是 open 或 resolved")
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit")) // 没填、写错都按默认
	offset, _ := strconv.Atoi(c.Query("offset"))
	list, total, err := h.Incidents.List(c.Request.Context(),
		incident.ListFilter{Scope: scope, Status: status, Query: c.Query("q"), Limit: limit, Offset: offset})
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"incidents": list, "total": total})
}

// getIncident 返回故障详情和时间线。GET /api/v1/incidents/:id
func (h *Handlers) getIncident(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	detail, err := h.Incidents.Get(c.Request.Context(), id)
	if err != nil {
		incidentError(c, err)
		return
	}
	c.JSON(http.StatusOK, detail)
}

// resolveIncidentRequest 是“解决”的请求体：原因必填。
type resolveIncidentRequest struct {
	RootCause  string `json:"root_cause"`
	ResolvedBy string `json:"resolved_by"` // 旧版页面填的操作人；现在记登录的用户名（见 operatorFrom）
	MakeDraft  bool   `json:"make_draft"`  // 同时生成知识库复盘草稿
}

// resolveIncident 人工确认原因并解决故障。POST /api/v1/incidents/:id/resolve
func (h *Handlers) resolveIncident(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req resolveIncidentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	by := operatorFrom(c, req.ResolvedBy)
	inc, err := h.Incidents.Resolve(c.Request.Context(), id, incident.ResolveRequest{
		RootCause: req.RootCause, ResolvedBy: by, MakeDraft: req.MakeDraft,
	})
	if err != nil {
		incidentError(c, err)
		return
	}
	h.audit(c, "incident.resolve", "incident", strconv.Itoa(int(id)),
		fmt.Sprintf("解决故障 #%d《%s》", id, inc.Title), gin.H{"make_draft": req.MakeDraft})
	c.JSON(http.StatusOK, inc)
}

// draftIncident 把已解决的故障沉淀到知识库（生成草稿）。POST /api/v1/incidents/:id/draft
func (h *Handlers) draftIncident(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	inc, err := h.Incidents.MakeDraft(c.Request.Context(), id, actorOf(c))
	if err != nil {
		incidentError(c, err)
		return
	}
	h.audit(c, "incident.draft", "incident", strconv.Itoa(int(id)),
		fmt.Sprintf("把故障 #%d《%s》沉淀为知识库草稿", id, inc.Title), nil)
	c.JSON(http.StatusOK, inc)
}

// investigateIncident 人工触发（重新）调查。POST /api/v1/incidents/:id/investigate
func (h *Handlers) investigateIncident(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	inc, err := h.Incidents.Investigate(c.Request.Context(), id, actorOf(c))
	if err != nil {
		incidentError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, inc)
}

// splitIncidentRequest 是“拆成新故障”的请求体。
type splitIncidentRequest struct {
	AlertID uint `json:"alert_id"`
}

// splitIncident 把一条关联告警拆成新故障（归并猜错时用）。POST /api/v1/incidents/:id/split
func (h *Handlers) splitIncident(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	var req splitIncidentRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.AlertID == 0 {
		errorJSON(c, http.StatusBadRequest, "请求格式错误：要写明拆哪条告警（alert_id）")
		return
	}
	res, err := h.Incidents.Split(c.Request.Context(), id, req.AlertID, actorOf(c))
	if err != nil {
		incidentError(c, err)
		return
	}
	h.audit(c, "incident.split", "incident", strconv.Itoa(int(id)),
		fmt.Sprintf("把故障 #%d 的告警 %s 拆成新故障 #%d", id, res.Created.AlertName, res.Created.ID),
		gin.H{"alert_id": req.AlertID, "created": res.Created.ID})
	c.JSON(http.StatusOK, res)
}

// mergeIncidentsRequest 是“合并故障”的请求体：保留哪条、把哪些合并进去。
type mergeIncidentsRequest struct {
	TargetID    uint   `json:"target_id"`
	IncidentIDs []uint `json:"incident_ids"`
}

// mergeIncidents 把几条故障合并成一条。POST /api/v1/incidents/merge
func (h *Handlers) mergeIncidents(c *gin.Context) {
	var req mergeIncidentsRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.TargetID == 0 {
		errorJSON(c, http.StatusBadRequest, "请求格式错误：要写明保留哪条故障（target_id）和合并哪些（incident_ids）")
		return
	}
	inc, err := h.Incidents.Merge(c.Request.Context(), req.TargetID, req.IncidentIDs, actorOf(c))
	if err != nil {
		incidentError(c, err)
		return
	}
	ids := make([]string, 0, len(req.IncidentIDs))
	for _, id := range req.IncidentIDs {
		if id != req.TargetID {
			ids = append(ids, "#"+strconv.Itoa(int(id)))
		}
	}
	h.audit(c, "incident.merge", "incident", strconv.Itoa(int(req.TargetID)),
		fmt.Sprintf("把故障 %s 合并到 #%d", strings.Join(ids, "、"), req.TargetID), gin.H{"incident_ids": req.IncidentIDs})
	c.JSON(http.StatusOK, inc)
}

// alertSourceView 是给页面看的告警来源：怎么接入、怎么归并，不含令牌。
type alertSourceView struct {
	ID              string           `json:"id"`
	Type            string           `json:"type"`
	Name            string           `json:"name"`
	Description     string           `json:"description,omitempty"`
	WebhookPath     string           `json:"webhook_path"`
	AutoInvestigate bool             `json:"auto_investigate"`
	Grouping        groupingRuleView `json:"grouping"`
}

// groupingRuleView 是告警归并规则（补齐默认值后的），页面上显示“同一对象 10 分钟内归到一条故障，等 60 秒再调查”。
type groupingRuleView struct {
	Enabled       bool     `json:"enabled"`
	WindowMinutes int      `json:"window_minutes"`
	Labels        []string `json:"labels"`
	UseGroupKey   bool     `json:"use_group_key"`
	WaitSeconds   int      `json:"wait_seconds"`
}

// listAlertSources 列出环境登记的告警来源和通知对象，“故障”页面用它显示接入说明。
// GET /api/v1/alert-sources?project_id=demo&environment=dev
func (h *Handlers) listAlertSources(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok {
		return
	}
	env, err := h.Inventory.Environment(scope)
	if err != nil {
		errorJSON(c, http.StatusNotFound, err.Error())
		return
	}
	resp := gin.H{
		"sources": alertSourceViews(scope, env.AlertSources),
		"types":   alerting.Types(),
	}
	if h.Notify != nil {
		// 每种事件会发到哪里（按环境的通知规则）
		resp["notify"] = h.Notify.Plan(c.Request.Context(), scope.ProjectID, scope.Environment)
	}
	c.JSON(http.StatusOK, resp)
}

// alertSourceViews 把登记的告警来源转成页面上显示的样子（推送地址、是否自动调查，不含令牌）。
func alertSourceViews(scope inventory.Scope, sources []inventory.AlertSource) []alertSourceView {
	views := make([]alertSourceView, 0, len(sources))
	for _, s := range sources {
		views = append(views, alertSourceView{
			ID: s.ID, Type: s.Type, Name: s.Name, Description: s.Description,
			WebhookPath:     "/api/v1/alerts/" + scope.ProjectID + "/" + scope.Environment + "/" + s.ID,
			AutoInvestigate: s.ShouldInvestigate(),
			Grouping:        groupingView(s.GroupingRule()),
		})
	}
	return views
}

// groupingView 把归并规则转成页面用的样子。
func groupingView(r inventory.GroupingRule) groupingRuleView {
	return groupingRuleView{Enabled: r.Enabled, WindowMinutes: int(r.Window / time.Minute), Labels: r.Labels,
		UseGroupKey: r.UseGroupKey, WaitSeconds: int(r.Wait / time.Second)}
}

// incidentError 把故障服务的错误转成合适的状态码。
func incidentError(c *gin.Context, err error) {
	if errors.Is(err, incident.ErrNotFound) {
		errorJSON(c, http.StatusNotFound, err.Error())
		return
	}
	errorJSON(c, http.StatusBadRequest, err.Error())
}
