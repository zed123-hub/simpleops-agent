package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
)

// 通知渠道和通知规则（设计见 docs/design/22-告警通知渠道.md）。
//
// 渠道是全局的（设定 › 通知，管理员）：内置的网页提醒，加上邮件、飞书、企业微信、钉钉、Slack、Teams、Google Chat、通用 Webhook。
// 配好渠道不代表会发：故障按环境的规则发，任务按自己勾选的通知方式发（docs/design/30-任务通知与网页提醒.md）。
// 地址里带令牌、签名密钥、SMTP 密码都算机密：加密保存，接口只返回打了码的提示，修改时留空表示不改。
// 规则按环境（资源管理 › 环境卡片 › 通知规则，管理员）：哪些事件发到哪个渠道、邮件发给谁。

// notifyKinds 返回渠道种类和规则里能选的事件（页面画表单用）。GET /api/v1/notify/kinds
func (h *Handlers) notifyKinds(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"kinds": notify.Kinds, "events": notify.Events})
}

// listNotifyChannels 列出全部渠道（不含机密）和概况。GET /api/v1/notify/channels
func (h *Handlers) listNotifyChannels(c *gin.Context) {
	if !h.notifyReady(c) {
		return
	}
	list, err := h.Notify.ListChannels(c.Request.Context())
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"channels": list, "summary": h.Notify.Summarize(c.Request.Context())})
}

// getNotifyOptions 返回全局通知选项（现在只有“通知里带不带 SimpleOps 链接”）。GET /api/v1/notify/options
func (h *Handlers) getNotifyOptions(c *gin.Context) {
	if !h.notifyReady(c) {
		return
	}
	view, err := h.Notify.OptionsView(c.Request.Context())
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, view)
}

// saveNotifyOptions 保存全局通知选项，下一条通知就按新的发，记操作日志。PUT /api/v1/notify/options
func (h *Handlers) saveNotifyOptions(c *gin.Context) {
	var in notify.Options
	if !h.notifyReady(c) || !bindJSON(c, &in) {
		return
	}
	before := h.Notify.Options(c.Request.Context())
	view, err := h.Notify.SaveOptions(c.Request.Context(), in, actorOf(c))
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	onOff := map[bool]string{true: "带", false: "不带"}
	h.audit(c, "notify.options.update", "settings", "notify",
		fmt.Sprintf("通知里%s SimpleOps 页面链接（原来%s）", onOff[in.IncludeLink], onOff[before.IncludeLink]),
		gin.H{"include_link": in.IncludeLink})
	c.JSON(http.StatusOK, view)
}

// createNotifyChannel 新建渠道。POST /api/v1/notify/channels
func (h *Handlers) createNotifyChannel(c *gin.Context) {
	var in notify.ChannelInput
	if !h.notifyReady(c) || !bindJSON(c, &in) {
		return
	}
	ch, err := h.Notify.CreateChannel(c.Request.Context(), in, actorOf(c))
	if err != nil {
		notifyError(c, err)
		return
	}
	h.audit(c, "notify.channel.create", "notify_channel", strconv.Itoa(int(ch.ID)),
		fmt.Sprintf("新建通知渠道「%s」（%s）", ch.Name, notify.KindName(ch.Kind)), gin.H{"name": ch.Name, "kind": ch.Kind})
	c.JSON(http.StatusCreated, ch)
}

// updateNotifyChannel 修改渠道；机密字段留空表示不改，种类不能改。PUT /api/v1/notify/channels/:id
func (h *Handlers) updateNotifyChannel(c *gin.Context) {
	id, ok := idParam(c)
	var in notify.ChannelInput
	if !ok || !h.notifyReady(c) || !bindJSON(c, &in) {
		return
	}
	ch, err := h.Notify.UpdateChannel(c.Request.Context(), id, in, actorOf(c))
	if err != nil {
		notifyError(c, err)
		return
	}
	changed := []string{}
	if in.Secret.URL != "" {
		changed = append(changed, "地址")
	}
	if in.Secret.SignSecret != "" {
		changed = append(changed, "签名密钥")
	}
	if in.Secret.Password != "" {
		changed = append(changed, "密码")
	}
	h.audit(c, "notify.channel.update", "notify_channel", strconv.Itoa(int(id)),
		fmt.Sprintf("修改通知渠道「%s」", ch.Name), gin.H{"name": ch.Name, "kind": ch.Kind, "secret_changed": changed})
	c.JSON(http.StatusOK, ch)
}

// switchNotifyChannel 启用或停用渠道（停用后规则保留，但不发）。PATCH /api/v1/notify/channels/:id
func (h *Handlers) switchNotifyChannel(c *gin.Context) {
	id, ok := idParam(c)
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if !ok || !h.notifyReady(c) || !bindJSON(c, &req) {
		return
	}
	if req.Enabled == nil {
		errorJSON(c, http.StatusBadRequest, "需要 enabled")
		return
	}
	ch, err := h.Notify.SetEnabled(c.Request.Context(), id, *req.Enabled, actorOf(c))
	if err != nil {
		notifyError(c, err)
		return
	}
	verb := "停用"
	if ch.Enabled {
		verb = "启用"
	}
	h.audit(c, "notify.channel.switch", "notify_channel", strconv.Itoa(int(id)),
		fmt.Sprintf("%s通知渠道「%s」", verb, ch.Name), gin.H{"enabled": ch.Enabled})
	c.JSON(http.StatusOK, ch)
}

// deleteNotifyChannel 删除渠道：用到它的规则一起删掉，勾了它的任务去掉它。内置的网页提醒不能删。
// DELETE /api/v1/notify/channels/:id
func (h *Handlers) deleteNotifyChannel(c *gin.Context) {
	id, ok := idParam(c)
	if !ok || !h.notifyReady(c) {
		return
	}
	d, err := h.Notify.DeleteChannel(c.Request.Context(), id)
	if err != nil {
		notifyError(c, err)
		return
	}
	h.audit(c, "notify.channel.delete", "notify_channel", strconv.Itoa(int(id)),
		fmt.Sprintf("删除通知渠道「%s」（连带 %d 条通知规则，%d 个任务不再发到这里）", d.Channel.Name, d.Rules, d.Tasks),
		gin.H{"name": d.Channel.Name, "kind": d.Channel.Kind, "rules": d.Rules, "tasks": d.Tasks})
	c.JSON(http.StatusOK, gin.H{"deleted": true, "rules_deleted": d.Rules, "tasks_changed": d.Tasks})
}

// listNotifyChoices 列出任务编辑页里能勾的通知方式（只有名字和种类，和通知规则里显示的一样，所有人都能看）。
// GET /api/v1/notify/choices
func (h *Handlers) listNotifyChoices(c *gin.Context) {
	if !h.notifyReady(c) {
		return
	}
	list, err := h.Notify.Choices(c.Request.Context())
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"channels": list})
}

// testNotifyChannel 发一条测试消息：表单里还没保存的设置也能测（机密留空时用已保存的）。
// 发不出去时 HTTP 仍是 200，原因放在 error 字段（原因里不会出现地址和密钥）。POST /api/v1/notify/channels/test
func (h *Handlers) testNotifyChannel(c *gin.Context) {
	var in notify.TestInput
	if !h.notifyReady(c) || !bindJSON(c, &in) {
		return
	}
	problem, err := h.Notify.TestChannel(c.Request.Context(), in, actorOf(c))
	if err != nil {
		notifyError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": problem == "", "error": problem})
}

// listNotifyRules 返回一个环境的通知规则和“每种事件会发到哪里”。GET /api/v1/notify/rules?project_id=&environment=
func (h *Handlers) listNotifyRules(c *gin.Context) {
	scope, ok := scopeFromQuery(c)
	if !ok || !h.notifyReady(c) {
		return
	}
	if _, err := h.Inventory.Environment(scope); err != nil {
		errorJSON(c, http.StatusNotFound, err.Error())
		return
	}
	ctx := c.Request.Context()
	rules, err := h.Notify.Rules(ctx, scope.ProjectID, scope.Environment)
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"rules": rules,
		"plan":  h.Notify.Plan(ctx, scope.ProjectID, scope.Environment),
	})
}

// saveNotifyRules 整体替换一个环境的通知规则。PUT /api/v1/notify/rules
func (h *Handlers) saveNotifyRules(c *gin.Context) {
	var req struct {
		ProjectID   string             `json:"project_id"`
		Environment string             `json:"environment"`
		Rules       []notify.RuleInput `json:"rules"`
	}
	if !h.notifyReady(c) || !bindJSON(c, &req) {
		return
	}
	scope := inventory.Scope{ProjectID: req.ProjectID, Environment: req.Environment}
	if _, err := h.Inventory.Environment(scope); err != nil {
		errorJSON(c, http.StatusNotFound, err.Error())
		return
	}
	ctx := c.Request.Context()
	rules, err := h.Notify.SaveRules(ctx, scope.ProjectID, scope.Environment, req.Rules, actorOf(c))
	if err != nil {
		notifyError(c, err)
		return
	}
	h.audit(c, "notify.rules.update", "environment", scope.ProjectID+"/"+scope.Environment,
		fmt.Sprintf("修改环境 %s/%s 的通知规则（%d 条）", scope.ProjectID, scope.Environment, len(rules)), gin.H{"rules": len(rules)})
	c.JSON(http.StatusOK, gin.H{
		"rules": rules,
		"plan":  h.Notify.Plan(ctx, scope.ProjectID, scope.Environment),
	})
}

// notifyReady 检查通知服务是否可用（测试里可能没有）。
func (h *Handlers) notifyReady(c *gin.Context) bool {
	if h.Notify == nil {
		errorJSON(c, http.StatusServiceUnavailable, "通知功能未启用")
		return false
	}
	return true
}

// notifyError 把业务错误转成 HTTP 状态码。
func notifyError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, notify.ErrInvalid):
		errorJSON(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, notify.ErrNotFound):
		errorJSON(c, http.StatusNotFound, err.Error())
	default:
		errorJSON(c, http.StatusInternalServerError, err.Error())
	}
}

// bindJSON 解析请求体，失败时返回 400。
func bindJSON(c *gin.Context, v any) bool {
	if err := c.ShouldBindJSON(v); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误")
		return false
	}
	return true
}
