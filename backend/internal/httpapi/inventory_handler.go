package httpapi

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/credstore"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 本文件是“资源管理”的修改接口：增删改资源登记，以及把凭据交给 Agent。
// 查看资源用 resource_handler.go 里的 GET /resources。

// maxInventorySize 是一次提交的登记 JSON 最大字节数。
const maxInventorySize = 2 << 20

// getInventory 返回完整的登记 JSON 和是否可写。GET /api/v1/inventory
func (h *Handlers) getInventory(c *gin.Context) {
	doc, err := h.Editor.Document()
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp := gin.H{"path": h.Editor.Path(), "writable": true, "document": string(doc)}
	if err := h.Editor.Writable(); err != nil {
		resp["writable"], resp["readonly_reason"] = false, err.Error()
	}
	c.JSON(http.StatusOK, resp)
}

// replaceInventory 用请求体里的完整 JSON 替换登记。PUT /api/v1/inventory
func (h *Handlers) replaceInventory(c *gin.Context) {
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, maxInventorySize+1))
	if err != nil || len(raw) > maxInventorySize {
		errorJSON(c, http.StatusBadRequest, "登记内容读取失败或超过 2 MB")
		return
	}
	h.respondInventoryChange(c, h.Editor.ReplaceAll(raw))
}

// changeInventory 新增、修改或删除一个资源。POST /api/v1/inventory/changes
//
//	{"op": "add", "kind": "host", "project_id": "demo", "environment": "dev", "item": {...}}
//	{"op": "update", "kind": "middleware", "project_id": "demo", "environment": "dev", "id": "grafana", "item": {...}}
//	{"op": "delete", "kind": "mcp_server", "project_id": "demo", "environment": "dev", "id": "grafana-mcp"}
func (h *Handlers) changeInventory(c *gin.Context) {
	var change inventory.Change
	if err := c.ShouldBindJSON(&change); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	h.respondInventoryChange(c, h.Editor.Apply(change))
}

// respondInventoryChange 统一返回修改结果：校验不通过时返回 400 和全部问题。
func (h *Handlers) respondInventoryChange(c *gin.Context, err error) {
	var validation *inventory.ValidationError
	switch {
	case err == nil:
		c.JSON(http.StatusOK, gin.H{"ok": true, "scopes": h.Inventory.Scopes()})
	case errors.As(err, &validation):
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "没有保存：登记内容有问题", "problems": validation.Problems})
	default:
		errorJSON(c, http.StatusInternalServerError, err.Error())
	}
}

// credentialView 是凭据列表里的一行：名字、引用、大小、时间，加上哪些地方在用它（删之前心里有数）。
type credentialView struct {
	credstore.Info
	UsedBy []inventory.CredentialUse `json:"used_by"`
}

// listCredentials 列出网页上交给 Agent 的凭据（只有名字、大小、时间和谁在用，没有内容）。GET /api/v1/credentials
func (h *Handlers) listCredentials(c *gin.Context) {
	list, err := h.Credentials.List()
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	refs := make([]string, len(list))
	for i, info := range list {
		refs[i] = info.Ref
	}
	var uses map[string][]inventory.CredentialUse
	if h.Inventory != nil {
		uses = h.Inventory.CredentialUses(refs)
	}
	vendorRef := ""
	if h.VendorDocs != nil {
		vendorRef = h.VendorDocs.Current().GitHubTokenRef
	}
	out := make([]credentialView, len(list))
	for i, info := range list {
		used := append([]inventory.CredentialUse{}, uses[info.Ref]...)
		if vendorRef != "" && vendorRef == info.Ref {
			used = append(used, inventory.CredentialUse{Kind: "setting", ID: "vendor_docs"})
		}
		out[i] = credentialView{Info: info, UsedBy: used}
	}
	c.JSON(http.StatusOK, gin.H{"credentials": out})
}

// putCredentialRequest 是写入凭据的请求体。
type putCredentialRequest struct {
	Value string `json:"value"`
}

// putCredential 写入或覆盖一个凭据，返回它的引用。PUT /api/v1/credentials/:name
func (h *Handlers) putCredential(c *gin.Context) {
	var req putCredentialRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "需要 value")
		return
	}
	info, err := h.Credentials.Put(c.Param("name"), req.Value)
	if err != nil {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	c.JSON(http.StatusOK, info)
}

// deleteCredential 删除一个凭据。DELETE /api/v1/credentials/:name
func (h *Handlers) deleteCredential(c *gin.Context) {
	err := h.Credentials.Delete(c.Param("name"))
	switch {
	case errors.Is(err, credstore.ErrNotFound):
		errorJSON(c, http.StatusNotFound, err.Error())
	case err != nil:
		errorJSON(c, http.StatusBadRequest, err.Error())
	default:
		c.Status(http.StatusNoContent)
	}
}

// probeMCPRequest 是“连接并列出工具”的请求：一份还没保存的 MCP 接入登记（allowed_tools 可以先空着）。
type probeMCPRequest struct {
	Server inventory.MCPServer `json:"server"`
}

// probeMCP 用一份还没保存的 MCP 接入登记试连一次，返回服务提供的全部工具和默认勾选建议。
// POST /api/v1/mcp/probe
//
// 只给管理员：stdio 方式会真的在本机启动登记的程序，http 方式会带着凭据访问登记的地址。
// 试连不保存任何东西，也不进连接缓存。
func (h *Handlers) probeMCP(c *gin.Context) {
	if h.MCP == nil {
		errorJSON(c, http.StatusServiceUnavailable, "没有启用 MCP 接入")
		return
	}
	var req probeMCPRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	server := req.Server
	if problems := inventory.ValidateMCPConnection(server); len(problems) > 0 {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "还不能试连：登记内容有问题", "problems": problems})
		return
	}
	where := server.URL
	if server.Transport == inventory.MCPTransportStdio {
		where = server.Command
	}
	h.audit(c, "mcp.probe", "mcp_server", server.ID, fmt.Sprintf("试连 MCP 服务 %s（%s）", server.Name, where), nil)

	probed, err := h.MCP.Probe(c.Request.Context(), server)
	if err != nil {
		errorJSON(c, http.StatusBadGateway, "连不上 MCP 服务："+err.Error())
		return
	}
	c.JSON(http.StatusOK, probed)
}
