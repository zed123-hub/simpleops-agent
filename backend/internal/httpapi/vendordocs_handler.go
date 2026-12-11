package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/vendordocs"
)

// 设定 › 联网资料（docs/design/28）：总开关、无人值守开关、来源目录（停用 / 自己加）、GitHub 令牌、代理，
// 以及“试查”（管理员保存前先试一下某个来源能不能取到）。都只有管理员能用。

// getVendorDocs GET /api/v1/settings/vendor-docs
func (h *Handlers) getVendorDocs(c *gin.Context) {
	if h.VendorDocs == nil {
		errorJSON(c, http.StatusNotFound, "没有提供联网查官方资料")
		return
	}
	c.JSON(http.StatusOK, h.VendorDocs.View())
}

// saveVendorDocs PUT /api/v1/settings/vendor-docs：保存并立即生效，记操作日志（不记令牌内容，令牌本来也只是引用）。
func (h *Handlers) saveVendorDocs(c *gin.Context) {
	if h.VendorDocs == nil {
		errorJSON(c, http.StatusNotFound, "没有提供联网查官方资料")
		return
	}
	var req vendordocs.Settings
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	before := h.VendorDocs.Current()
	view, err := h.VendorDocs.Save(c.Request.Context(), req, actorOf(c))
	if errors.Is(err, vendordocs.ErrInvalid) {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	h.audit(c, "settings.vendor_docs.update", "settings", "vendor_docs", vendorDocsSummary(before, view.Settings),
		gin.H{"enabled": view.Enabled, "unattended": view.Unattended, "disabled": view.Disabled,
			"custom": len(view.Custom), "github_token": view.GitHubTokenRef != "", "proxy": view.ProxyURL != ""})
	c.JSON(http.StatusOK, view)
}

// testVendorDocs POST /api/v1/settings/vendor-docs/test：按请求查一次（不记证据）。总开关关着也能试。
func (h *Handlers) testVendorDocs(c *gin.Context) {
	if h.VendorDocs == nil {
		errorJSON(c, http.StatusNotFound, "没有提供联网查官方资料")
		return
	}
	var req vendordocs.Request
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Product) == "" {
		errorJSON(c, http.StatusBadRequest, "要写 product（来源编号）")
		return
	}
	res, err := h.VendorDocs.Lookup(c.Request.Context(), req)
	if errors.Is(err, vendordocs.ErrBadVersion) || errors.Is(err, vendordocs.ErrUnknownProduct) {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		// 连不上、来源里没有这个版本等：照常 200，页面显示原因
		c.JSON(http.StatusOK, gin.H{"ok": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "result": res})
}

// vendorDocsSummary 是操作日志里的一句话。
func vendorDocsSummary(before, after vendordocs.Settings) string {
	onOff := func(b bool) string {
		if b {
			return "开"
		}
		return "关"
	}
	return fmt.Sprintf("联网查官方资料：总开关 %s → %s，无人值守 %s → %s，停用来源 %d 个，自己加的来源 %d 个",
		onOff(before.Enabled), onOff(after.Enabled), onOff(before.Unattended), onOff(after.Unattended), len(after.Disabled), len(after.Custom))
}
