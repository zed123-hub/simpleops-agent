package httpapi

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// 限定了项目的接口令牌（知识库平台“设定 › 接口令牌”里勾了“只允许这些项目”）：
// 一个知识库平台给几套 SimpleOps Agent 共用时（一套 Agent 管一个项目），每套的令牌只能碰自己的项目。
//   - 只能用 Agent 和别的程序需要的那几个接口：平台信息、项目列表、只读的文档接口（来源预览、选范本）、
//     引用状态、给程序用的写入接口，以及 MCP（在 kbmcp 里按项目过滤）；
//   - 带项目的请求（查询参数 project_id、请求体里的 project_id、文档或目录所在的项目）不在允许的项目里就拒绝。
// 没限定项目的令牌和网页登录不受影响。

// tokenScopedRoutes 是限定了项目的令牌能用的接口，值说明怎么核对项目。
var tokenScopedRoutes = map[string]string{
	"GET /api/v1/info":     "",
	"GET /api/v1/me":       "",
	"GET /api/v1/projects": "",
	"GET /api/v1/scopes":   "",

	"GET /api/v1/knowledge/folders":   "query",
	"GET /api/v1/knowledge/documents": "query",

	"GET /api/v1/knowledge/documents/:id":                        "document",
	"GET /api/v1/knowledge/documents/:id/versions":               "document",
	"GET /api/v1/knowledge/documents/:id/versions/:no":           "document",
	"GET /api/v1/knowledge/documents/:id/versions/:no/file":      "document",
	"GET /api/v1/knowledge/documents/:id/versions/:no/file/info": "document",
	"GET /api/v1/knowledge/documents/:id/versions/:no/sheet":     "document",
	"GET /api/v1/knowledge/documents/:id/versions/:no/diagram":   "document",
	"PUT /api/v1/knowledge/integration/documents/:id/content":    "document",
	"PATCH /api/v1/knowledge/integration/folders/:id":            "folder",
	"POST /api/v1/knowledge/integration/documents":               "body", // integrationLibrary 里核对
	"POST /api/v1/knowledge/integration/folders":                 "body",
	"POST /api/v1/knowledge/integration/incident-drafts":         "body",
	"POST /api/v1/knowledge/citations":                           "", // 只回答文档还在不在、有没有新版本
}

// guardTokenProjects 是限定了项目的令牌的门。
func (h *Handlers) guardTokenProjects() gin.HandlerFunc {
	return func(c *gin.Context) {
		p := principalOf(c)
		if p.TokenID == 0 || len(p.Projects) == 0 {
			c.Next()
			return
		}
		check, ok := tokenScopedRoutes[c.Request.Method+" "+c.FullPath()]
		if !ok {
			errorJSON(c, http.StatusForbidden, fmt.Sprintf("这个令牌只允许项目 %s，只能用检索和程序写入的接口", strings.Join(p.Projects, "、")))
			return
		}
		switch check {
		case "query":
			if !h.allowProject(c, c.Query("project_id")) {
				return
			}
		case "document", "folder":
			id, ok := idParam(c)
			if !ok {
				c.Abort()
				return
			}
			lookup := h.Knowledge.DocumentLibrary
			if check == "folder" {
				lookup = h.Knowledge.FolderLibrary
			}
			lib, err := lookup(c.Request.Context(), id)
			if err != nil {
				knowledgeError(c, err)
				return
			}
			if !h.allowProject(c, lib.ProjectID) {
				return
			}
		}
		c.Next()
	}
}

// allowProject 核对调用方能不能碰这个项目；不能时回答 403 并返回 false。
func (h *Handlers) allowProject(c *gin.Context, projectID string) bool {
	p := principalOf(c)
	if p.AllowsProject(strings.TrimSpace(projectID)) {
		return true
	}
	errorJSON(c, http.StatusForbidden, fmt.Sprintf("这个令牌只允许项目 %s，不能碰项目 %q", strings.Join(p.Projects, "、"), projectID))
	return false
}
