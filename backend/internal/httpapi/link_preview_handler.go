package httpapi

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/linktemplate"
)

// POST /middlewares/link-preview：资源管理里 Prometheus、日志来源的“试打开链接”（管理员）。
// 用编辑框里还没保存的登记，按示例查询和最近 1 小时生成一条证据链接，让管理员用只读账号点开看看。
// 只是拼地址，不访问任何系统，所以不记操作日志。生成规则和证据里的一样（inventory.SourceLink）。

// linkPreviewRequest 是“试打开链接”的请求：编辑框里的登记 + 它所在的项目和环境（grafana_link 要在那里找 Grafana）。
type linkPreviewRequest struct {
	Middleware  inventory.Middleware `json:"middleware"`
	ProjectID   string               `json:"project_id"`
	Environment string               `json:"environment"`
}

// previewSampleQuery 是各类来源试打开时用的示例查询。
var previewSampleQuery = map[string]string{
	inventory.MiddlewarePrometheus: "up",
	inventory.MiddlewareLoki:       `{job=~".+"}`,
}

// previewMiddlewareLink 生成一条示例证据链接。
// 成功：ok、link、label、query（示例查询）、mode（template = 按链接模板；explore = Grafana Explore，只读角色打不开）。
// 失败：ok=false、problem{code, message, detail}。code：template（模板写错了，detail 是原因）、
// grafana_missing（grafana_link 指向的 Grafana 没登记）、none（什么都没配，证据不带链接）。页面按 code 换成当前语言。
func (h *Handlers) previewMiddlewareLink(c *gin.Context) {
	var req linkPreviewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	mw := req.Middleware
	query, ok := previewSampleQuery[mw.Type]
	if !ok {
		errorJSON(c, http.StatusBadRequest, "只有 prometheus、loki 类型的证据带查看链接")
		return
	}
	hasTemplate := strings.TrimSpace(mw.LinkTemplate) != ""
	if hasTemplate {
		if err := linktemplate.Validate(mw.LinkTemplate, mw.GrafanaLink != nil); err != nil {
			c.JSON(http.StatusOK, gin.H{"ok": false, "problem": middlewareProblem{
				Code: "template", Message: "link_template 写得不对", Detail: err.Error()}})
			return
		}
	}
	scope := inventory.Scope{ProjectID: req.ProjectID, Environment: req.Environment}
	end := time.Now()
	link, label := h.Inventory.SourceLink(scope, &mw, mw.Type, query, end.Add(-time.Hour), end)
	if link == "" {
		problem := middlewareProblem{Code: "none", Message: "没有填 link_template，也没有 grafana_link，证据不会带查看链接"}
		if mw.GrafanaLink != nil {
			problem = middlewareProblem{Code: "grafana_missing", Detail: mw.GrafanaLink.GrafanaID,
				Message: "grafana_link 指向的 Grafana（" + mw.GrafanaLink.GrafanaID + "）在这个环境里还没登记，证据不会带查看链接"}
		}
		c.JSON(http.StatusOK, gin.H{"ok": false, "problem": problem})
		return
	}
	mode := "template"
	if !hasTemplate {
		mode = "explore"
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "link": link, "label": label, "query": query, "mode": mode})
}
