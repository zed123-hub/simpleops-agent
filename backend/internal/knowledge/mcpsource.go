package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/sensitive"
)

// 外部知识库：资源管理里登记、勾了“这是知识库”的 MCP 接入（inventory.MCPKnowledge 写明检索工具和参数名）。
//
// 各家返回的格式不一样，这里尽量认常见的写法：
//   - 优先看结构化结果（structuredContent），没有就把文字结果当 JSON 解析，都不是 JSON 时整段文字当一条结果；
//   - JSON 里找结果列表：顶层就是数组，或者 results / hits / documents / chunks / data / items 字段；
//   - 每条结果认 id、title（document_name、doc_name、semantic_identifier…）、url（link、source…）、
//     正文（text、content、snippet、chunk、blurb、content_with_weight…）、更新时间、分数。
// 结果里的密码、令牌等照样打码（和其他 MCP 工具的结果一样）。

type mcpSource struct {
	mgr    *mcpclient.Manager
	scope  inventory.Scope
	server inventory.MCPServer
}

func (s *mcpSource) id() string   { return "mcp:" + s.server.ID }
func (s *mcpSource) name() string { return s.server.Name }

// 外部知识库默认要几条（没有 top_k 参数的就由对方决定）。
const externalTopK = 5

func (s *mcpSource) search(ctx context.Context, q Query) ([]Hit, []string, error) {
	k := s.server.Knowledge
	args := map[string]any{}
	for key, v := range k.ExtraArgs {
		args[key] = v
	}
	queryArg := k.QueryArg
	if queryArg == "" {
		queryArg = "query"
	}
	args[queryArg] = q.Text
	if k.TopKArg != "" {
		topK := q.TopK
		if topK <= 0 {
			topK = externalTopK
		}
		args[k.TopKArg] = topK
	}
	result, err := s.mgr.Call(ctx, s.scope.ResourceRef(s.server.ID), s.server, k.SearchTool, args)
	if err != nil {
		return nil, nil, err
	}
	if result.IsError {
		return nil, nil, fmt.Errorf("%s", truncate(textOf(result), 300))
	}
	hits := parseResults(result)
	for i := range hits {
		hits[i].SourceID, hits[i].SourceName = s.id(), s.name()
		hits[i].Content, _ = sensitive.MaskSecrets(hits[i].Content)
	}
	return hits, nil, nil
}

// textOf 拼起结果里的文字内容。
func textOf(result *mcp.CallToolResult) string {
	var parts []string
	for _, c := range result.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, t.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// parseResults 把一次检索的结果转成命中列表。
func parseResults(result *mcp.CallToolResult) []Hit {
	if result.StructuredContent != nil {
		if raw, err := json.Marshal(result.StructuredContent); err == nil {
			if hits, ok := parseJSON(raw); ok {
				return hits
			}
		}
	}
	// 文字结果：可能每段是一条 JSON，也可能整段是 JSON，或者就是一段话。
	var hits []Hit
	for _, c := range result.Content {
		t, ok := c.(*mcp.TextContent)
		if !ok || strings.TrimSpace(t.Text) == "" {
			continue
		}
		if parsed, ok := parseJSON([]byte(t.Text)); ok {
			hits = append(hits, parsed...)
			continue
		}
		hits = append(hits, Hit{Content: strings.TrimSpace(t.Text)})
	}
	return hits
}

// 结果列表可能在的字段。
var listKeys = []string{"results", "hits", "documents", "chunks", "data", "items", "records", "matches"}

// parseJSON 在 JSON 里找结果列表；不是 JSON 时返回 false。
func parseJSON(raw []byte) ([]Hit, bool) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, false
	}
	list := findList(v, 0)
	if list == nil {
		// 是 JSON 但没有列表：一条结果（例如对方直接返回了一篇文档）。
		if obj, ok := v.(map[string]any); ok {
			if hit, ok := hitFrom(obj); ok {
				return []Hit{hit}, true
			}
		}
		return []Hit{{Content: truncate(string(raw), 4000)}}, true
	}
	hits := make([]Hit, 0, len(list))
	for _, item := range list {
		switch x := item.(type) {
		case string:
			if strings.TrimSpace(x) != "" {
				hits = append(hits, Hit{Content: x})
			}
		case map[string]any:
			if hit, ok := hitFrom(x); ok {
				hits = append(hits, hit)
			}
		}
	}
	return hits, true
}

// findList 找结果数组：顶层数组，或者常见字段里的数组（最多往下找两层，例如 {"data": {"chunks": [...]}}）。
func findList(v any, depth int) []any {
	switch x := v.(type) {
	case []any:
		return x
	case map[string]any:
		if depth > 2 {
			return nil
		}
		for _, key := range listKeys {
			if inner, ok := x[key]; ok {
				if list := findList(inner, depth+1); list != nil {
					return list
				}
			}
		}
	}
	return nil
}

var (
	idKeys      = []string{"id", "doc_id", "document_id", "chunk_id", "uuid"}
	titleKeys   = []string{"title", "document_name", "doc_name", "docnm_kwd", "document_keyword", "semantic_identifier", "name", "file_name"}
	urlKeys     = []string{"url", "link", "source_url", "uri", "source", "href"}
	textKeys    = []string{"text", "content", "snippet", "chunk", "blurb", "content_with_weight", "content_ltks", "highlight", "page_content", "body", "summary"}
	updatedKeys = []string{"updated_at", "update_time", "updated", "last_modified", "modified_at"}
	scoreKeys   = []string{"score", "similarity", "relevance", "relevance_score", "distance"}
)

// hitFrom 从一条结果对象里认出字段。正文和标题都没有时丢掉。
func hitFrom(obj map[string]any) (Hit, bool) {
	hit := Hit{
		ID:      firstString(obj, idKeys),
		Title:   firstString(obj, titleKeys),
		URL:     firstString(obj, urlKeys),
		Content: firstString(obj, textKeys),
	}
	if !strings.HasPrefix(hit.URL, "http://") && !strings.HasPrefix(hit.URL, "https://") {
		hit.URL = "" // 只认网址（source 字段有时是“文件名”之类）
	}
	if raw := firstString(obj, updatedKeys); raw != "" {
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02"} {
			if t, err := time.Parse(layout, raw); err == nil {
				hit.UpdatedAt = &t
				break
			}
		}
	}
	for _, key := range scoreKeys {
		if f, ok := obj[key].(float64); ok {
			hit.Score = f
			break
		}
	}
	if hit.Content == "" && hit.Title == "" {
		return hit, false
	}
	return hit, true
}

// firstString 按顺序找第一个有值的字段，数字也转成文字；数组取文字元素拼起来（例如 highlight 是多段）。
func firstString(obj map[string]any, keys []string) string {
	for _, key := range keys {
		switch v := obj[key].(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		case float64:
			return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%f", v), "0"), ".")
		case []any:
			var parts []string
			for _, item := range v {
				if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
					parts = append(parts, s)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, " … ")
			}
		}
	}
	return ""
}

// truncate 按字符截断。
func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
