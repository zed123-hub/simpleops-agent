package httpapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/productdocs"
)

// 官方文档（SimpleOps 使用手册）给页面用的两个接口，设计见 docs/design/17：
//   - 头像菜单的“使用手册”：有 GitHub 地址时在系统浏览器打开，没有时在右侧预览里看安装包副本；
//   - 来源里的官方文档：在右侧预览里显示正文（GitHub 禁止被 iframe 内嵌，所以不直接嵌网页）。
// 只能取目录里列出的页，和 Agent 的 read_simpleops_docs 走同一套缓存和联网规则。

// productDocsInfo 是 GET /api/v1/product-docs 的返回。
type productDocsInfo struct {
	Available bool   `json:"available"`
	Version   string `json:"version,omitempty"` // 正式版本号，或“开发版”
	WebURL    string `json:"web_url,omitempty"` // 手册目录在网上的地址，没配时为空
}

// getProductDocsInfo 返回官方文档是否可用和网上的地址。GET /api/v1/product-docs
func (h *Handlers) getProductDocsInfo(c *gin.Context) {
	d := h.ProductDocs
	if d == nil || !d.Available() {
		c.JSON(http.StatusOK, productDocsInfo{})
		return
	}
	c.JSON(http.StatusOK, productDocsInfo{Available: true, Version: d.VersionLabel(), WebURL: d.WebIndexURL()})
}

// productDocPage 是 GET /api/v1/product-docs/pages/:name 的返回。
type productDocPage struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Content     string   `json:"content"`
	Headings    []string `json:"headings"`
	Version     string   `json:"version"`
	Source      string   `json:"source"`       // online / local
	SourceLabel string   `json:"source_label"` // GitHub、联网、安装包副本
	URL         string   `json:"url,omitempty"`
}

// getProductDocPage 取官方文档的一页（index 是目录）。GET /api/v1/product-docs/pages/:name
func (h *Handlers) getProductDocPage(c *gin.Context) {
	d := h.ProductDocs
	if d == nil || !d.Available() {
		errorJSON(c, http.StatusNotFound, "没有启用官方文档")
		return
	}
	page, _, err := d.Page(c.Request.Context(), c.Param("name"))
	switch {
	case errors.Is(err, productdocs.ErrUnknownPage):
		errorJSON(c, http.StatusNotFound, "官方文档目录里没有这一页")
		return
	case err != nil:
		errorJSON(c, http.StatusBadGateway, "取不到官方文档："+err.Error())
		return
	}
	headings := page.Headings
	if headings == nil {
		headings = []string{}
	}
	c.JSON(http.StatusOK, productDocPage{
		Name: page.Name, Title: page.Title, Content: page.Content, Headings: headings,
		Version: page.Version, Source: page.Source, SourceLabel: d.SourceLabel(page), URL: page.URL,
	})
}
