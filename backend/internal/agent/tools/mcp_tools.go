package tools

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
	"github.com/eino-contrib/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
	"github.com/zed123-hub/simpleops-agent/internal/sensitive"
	"github.com/zed123-hub/simpleops-agent/internal/textclean"
)

// 本文件把项目方 MCP 服务里的工具包装成 Agent 工具。
//
// 包装后的工具和内置工具遵守同样的约定：只能用本环境登记的接入、每次调用都留证据、
// 失败不中断对话。区别是工具的名称、说明和参数格式都来自 MCP 服务本身。

const (
	// mcpResultForModel 是交给模型的结果最多多少字，太长会挤占模型的上下文。
	mcpResultForModel = 8000
	// mcpResultUnattended 是没人看着的回答（故障自动调查、任务）里交给模型的结果最多多少字。
	// 这些回答有 token 上限，而每条结果在后面每调用一次模型时都要重发一遍（有一次调查里整份 Pod YAML、
	// 一大段日志就是这样把 30 万用掉的）。截断处有标记，模型需要细节时可以换更精确的参数再查。
	mcpResultUnattended = 4000
	// mcpDetailForUser 是来源详情里保存的结果最多多少字。
	mcpDetailForUser = 4000
)

// buildMCPTools 连接本环境登记的所有 MCP 接入，返回允许调用的工具。
// 某个接入连不上时不影响其它工具，原因放进 unavailable，告诉模型和日志。
// 在资源管理里整个停用的接入不去连接，记进 unavailable；停用的单个工具不交给模型，记进 disabled。
func buildMCPTools(ctx context.Context, rc *runContext) (built []*mcpTool, labels map[string]string, unavailable, disabled []string) {
	labels = map[string]string{}
	if rc.deps.MCP == nil {
		return nil, labels, nil, nil
	}
	servers, err := rc.deps.Inventory.MCPServers(rc.scope)
	if err != nil {
		return nil, labels, []string{err.Error()}, nil
	}
	for _, server := range servers {
		if rc.switches.ServerDisabled(server.ID) {
			unavailable = append(unavailable, fmt.Sprintf("%s「%s」已在资源管理里停用", server.ID, server.Name))
			continue
		}
		ref := rc.scope.ResourceRef(server.ID)
		mcpTools, missing, err := rc.deps.MCP.Tools(ctx, ref, server)
		if err != nil {
			unavailable = append(unavailable, fmt.Sprintf("%s「%s」连不上：%v", server.ID, server.Name, err))
			continue
		}
		if len(missing) > 0 {
			unavailable = append(unavailable, fmt.Sprintf("%s「%s」没有提供这些登记的工具：%s",
				server.ID, server.Name, strings.Join(missing, "、")))
		}
		linkTarget := linkMiddleware(rc, server)
		for _, mt := range mcpTools {
			// 勾成知识库的接入：检索工具由“查知识库”统一调用（结果和自家知识库合在一起），不再单独给模型。
			if server.Knowledge != nil && mt.Name == server.Knowledge.SearchTool {
				continue
			}
			if rc.switches.MCPToolDisabled(server.ID, mt.Name) {
				disabled = append(disabled, fmt.Sprintf("%s：%s（%s）", server.Name, mt.Name, modelToolName(server.ID, mt.Name)))
				continue
			}
			t := &mcpTool{rc: rc, server: server, ref: ref, tool: mt, name: modelToolName(server.ID, mt.Name), linkTarget: linkTarget}
			built = append(built, t)
			labels[t.name] = server.Name + "：" + mt.Name
		}
	}
	return built, labels, unavailable, disabled
}

// mcpTool 是一个包装好的 MCP 工具。
type mcpTool struct {
	rc     *runContext
	server inventory.MCPServer
	ref    string    // MCP 接入的唯一标识，例如 "demo/dev/grafana-mcp"
	tool   *mcp.Tool // MCP 服务提供的工具定义
	name   string    // 交给模型的工具名
	// linkTarget 是这个 MCP 接入对应的中间件（有浏览器地址时），用来给证据生成可以点开的链接。
	linkTarget *inventory.Middleware
}

// linkMiddleware 找到 MCP 接入对应的中间件；没有关联、或中间件没有地址时返回 nil。
func linkMiddleware(rc *runContext, server inventory.MCPServer) *inventory.Middleware {
	if server.MiddlewareID == "" {
		return nil
	}
	mw, err := rc.deps.Inventory.Middleware(rc.scope, server.MiddlewareID)
	if err != nil || mw.LinkBaseURL() == "" {
		return nil
	}
	return mw
}

// Info 把 MCP 工具的说明和参数格式转换成 Eino 的工具信息。
func (t *mcpTool) Info(_ context.Context) (*schema.ToolInfo, error) {
	desc := prompts.Render("tools/mcp-tool.tmpl", map[string]string{
		"Server": t.server.Name, "Tool": t.tool.Name, "Desc": truncate(t.tool.Description, 1000)})
	return &schema.ToolInfo{
		Name:        t.name,
		Desc:        desc,
		ParamsOneOf: schema.NewParamsOneOfByJSONSchema(inputSchema(t.tool.InputSchema)),
	}, nil
}

// InvokableRun 调用 MCP 工具，并把结果记成一条证据。
func (t *mcpTool) InvokableRun(ctx context.Context, argumentsInJSON string, _ ...tool.Option) (string, error) {
	item := evidence.Evidence{
		Kind:   evidence.KindMCP,
		Title:  t.server.Name + "：" + toolTitle(t.tool),
		Target: t.ref,
		Query:  truncate(t.tool.Name+" "+compactJSON(argumentsInJSON), 1000),
	}
	finish := func(status evidence.Status, summary, errText string, data any) (string, error) {
		item.Status, item.Summary, item.Error = status, summary, errText
		raw, err := json.Marshal(t.rc.record(item, data))
		return string(raw), err
	}

	args := map[string]any{}
	if strings.TrimSpace(argumentsInJSON) != "" {
		if err := json.Unmarshal([]byte(argumentsInJSON), &args); err != nil {
			return finish(evidence.StatusError, "参数不是有效的 JSON 对象", err.Error(), nil)
		}
	}

	callCtx, cancel := context.WithTimeout(ctx, t.server.Timeout())
	defer cancel()
	result, err := t.rc.deps.MCP.Call(callCtx, t.ref, t.server, t.tool.Name, args)
	if err != nil {
		return finish(evidence.StatusError, "调用失败", err.Error(), nil)
	}

	text := textclean.Printable(resultText(result))  // 去掉二进制等不可打印内容
	text, maskedCount := sensitive.MaskSecrets(text) // 项目方的服务可能把配置、令牌原样返回，交给模型和页面之前先打码
	summary := mcpSummary(text)                      // 在加打码说明之前写摘要，整份 YAML/JSON 才解析得了
	if maskedCount > 0 {
		text += fmt.Sprintf("\n[SimpleOps 已把结果里 %d 处密码、令牌等打码]", maskedCount)
	}
	item.Detail = truncate(text, mcpDetailForUser)
	if t.linkTarget != nil {
		item.Link, item.LinkLabel = evidenceLink(t.linkTarget, text)
	}
	switch {
	case result.IsError:
		return finish(evidence.StatusError, "工具返回错误："+truncate(oneLine(text), 200), truncate(text, 500), nil)
	case strings.TrimSpace(text) == "":
		return finish(evidence.StatusEmpty, "调用成功，但没有返回内容", "", nil)
	default:
		limit := mcpResultForModel
		if t.rc.unattended {
			limit = mcpResultUnattended
		}
		return finish(evidence.StatusOK, summary, "",
			map[string]any{"result": truncate(text, limit)})
	}
}

var (
	// absoluteURLPattern 匹配结果里的完整地址（允许 JSON 转义的 \u0026 等，稍后还原）。
	absoluteURLPattern = regexp.MustCompile(`https?://[^\s"'<>]+`)
	// relativeURLPattern 匹配 JSON 里 "url": "/d/xxx" 这样的相对路径（Grafana 的看板地址就是这样）。
	relativeURLPattern = regexp.MustCompile(`"url"\s*:\s*"(/[^"\s]*)"`)
	// jsonURLUnescaper 还原 JSON 里常见的转义写法。
	jsonURLUnescaper = strings.NewReplacer(`\u0026`, "&", `\u003d`, "=", `\/`, "/")
)

// evidenceLink 从 MCP 结果里找一个能在浏览器里打开、用来核对的地址：
//
//  1. 结果里的完整地址：是中间件的后端地址（url）就换成给人用的地址（browser_url）；
//  2. 结果里 "url": "/d/xxx" 这样的相对路径：拼上给人用的地址；
//  3. 都没有：链接到中间件首页。
//
// 安全起见，只生成指向这个登记过的中间件的链接。结果里出现的其它网址（可能来自日志里被人写入的内容）一律忽略。
func evidenceLink(mw *inventory.Middleware, text string) (link, label string) {
	base := strings.TrimRight(mw.LinkBaseURL(), "/")
	backend := strings.TrimRight(mw.URL, "/")
	openIn := "在 " + mw.Name + " 中打开"

	for _, raw := range absoluteURLPattern.FindAllString(text, 20) {
		found := cleanURL(raw)
		switch {
		case backend != "" && hasURLPrefix(found, backend):
			return base + strings.TrimPrefix(found, backend), openIn
		case hasURLPrefix(found, base):
			return found, openIn
		}
	}
	if match := relativeURLPattern.FindStringSubmatch(text); match != nil {
		return base + cleanURL(match[1]), openIn
	}
	return base, "打开 " + mw.Name
}

// cleanURL 还原 JSON 转义，去掉末尾的标点和残留的反斜杠部分。
func cleanURL(raw string) string {
	found := jsonURLUnescaper.Replace(raw)
	if i := strings.IndexByte(found, '\\'); i >= 0 {
		found = found[:i]
	}
	return strings.TrimRight(found, ".,;:)]}")
}

// hasURLPrefix 判断 url 是否以 base 开头，并且 base 后面是路径、参数或结尾（避免 :3000 匹配到 :30001）。
func hasURLPrefix(url, base string) bool {
	if !strings.HasPrefix(url, base) {
		return false
	}
	rest := url[len(base):]
	return rest == "" || rest[0] == '/' || rest[0] == '?' || rest[0] == '#'
}

// inputSchema 把 MCP 工具的参数格式（JSON Schema）转换成 Eino 使用的类型。
// 转换失败时退回“没有参数”，不让一个格式奇怪的工具拖垮整轮对话。
func inputSchema(raw any) *jsonschema.Schema {
	fallback := &jsonschema.Schema{Type: "object"}
	if raw == nil {
		return fallback
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return fallback
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(data, &s); err != nil {
		return fallback
	}
	if s.Type == "" {
		s.Type = "object"
	}
	return &s
}

// resultText 把 MCP 工具的返回内容拼成文字。
func resultText(result *mcp.CallToolResult) string {
	var parts []string
	for _, content := range result.Content {
		switch c := content.(type) {
		case *mcp.TextContent:
			parts = append(parts, c.Text)
		case *mcp.EmbeddedResource:
			if c.Resource != nil && c.Resource.Text != "" {
				parts = append(parts, c.Resource.Text)
			} else if c.Resource != nil {
				parts = append(parts, "[资源 "+c.Resource.URI+"]")
			}
		case *mcp.ResourceLink:
			parts = append(parts, "[资源链接 "+c.URI+"]")
		case *mcp.ImageContent:
			parts = append(parts, "[图片，未展示]")
		case *mcp.AudioContent:
			parts = append(parts, "[音频，未展示]")
		}
	}
	// 只有结构化结果、没有文字时，把结构化结果转成 JSON 文字。
	if len(parts) == 0 && result.StructuredContent != nil {
		if raw, err := json.Marshal(result.StructuredContent); err == nil {
			parts = append(parts, string(raw))
		}
	}
	return strings.Join(parts, "\n")
}

// unsafeNameChars 是模型工具名里不允许出现的字符（OpenAI 兼容接口只接受字母、数字、_ -）。
var unsafeNameChars = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// modelToolName 生成交给模型的工具名，例如 mcp_grafana-mcp__search_dashboards。
// 带上接入 ID，避免两个 MCP 服务里的同名工具冲突；超过 64 个字符时用哈希缩短。
func modelToolName(serverID, toolName string) string {
	name := "mcp_" + unsafeNameChars.ReplaceAllString(serverID, "_") + "__" + unsafeNameChars.ReplaceAllString(toolName, "_")
	if len(name) <= 64 {
		return name
	}
	sum := sha1.Sum([]byte(serverID + "/" + toolName))
	return name[:55] + "_" + hex.EncodeToString(sum[:4])
}

// toolTitle 返回工具的显示名：优先用 MCP 服务给的标题。
func toolTitle(t *mcp.Tool) string {
	if t.Title != "" {
		return t.Title
	}
	if t.Annotations != nil && t.Annotations.Title != "" {
		return t.Annotations.Title
	}
	return t.Name
}

// compactJSON 把参数 JSON 压成一行，用于在来源里展示“调用了什么”。
func compactJSON(raw string) string {
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return strings.TrimSpace(raw)
	}
	out, err := json.Marshal(v)
	if err != nil {
		return strings.TrimSpace(raw)
	}
	return string(out)
}

// oneLine 把多行文字压成一行，用于摘要。
func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}
