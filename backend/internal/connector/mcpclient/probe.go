package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 本文件是资源管理页“连接并列出工具”用的试连：
// 用一份还没保存的登记连一次 MCP 服务，列出它提供的全部工具，并按服务的标注给出“默认勾选哪些”的建议。
// 试连不进连接缓存，用完就断开；它会真的启动 stdio 程序或访问 http 地址，所以接口只给管理员。

// Probed 是一次试连的结果。
type Probed struct {
	// Server 是 MCP 服务自报的名字和版本（握手时给出），可能为空。
	Server string `json:"server,omitempty"`
	// Tools 是服务提供的全部工具（按服务给出的顺序），带默认勾选建议。
	Tools []ProbedTool `json:"tools"`
	// Annotated 表示这个服务给工具标了只读 / 会改东西；false 时建议只是按工具名猜的。
	Annotated bool `json:"annotated"`
	// Notice 是给管理员的提醒代号（文字由页面按界面语言显示），没有时为空。目前只有 NoticeOwnKnowledge。
	Notice string `json:"notice,omitempty"`
}

// ProbedTool 是试连时看到的一个工具。
type ProbedTool struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	// Hint 是建议的依据：
	//   read_only    服务标注只读
	//   modifies     服务给别的工具标了只读、这个没标，按会改东西处理
	//   destructive  服务标注有破坏性（删除、覆盖……）
	//   name_read    服务没有标注，看名字像只读（get_ / list_ / search_ ……），请确认
	//   name_other   服务没有标注，看名字不像只读
	Hint string `json:"hint"`
	// Suggested 表示建议默认勾选（只读的才勾）。
	Suggested bool `json:"suggested"`
}

// Probe 用 server 这份登记连一次 MCP 服务，列出它提供的全部工具（不按 allowed_tools 过滤），用完就断开。
func (m *Manager) Probe(ctx context.Context, server inventory.MCPServer) (*Probed, error) {
	transport, err := m.dial(server)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()

	session, err := m.client.Connect(ctx, transport, nil)
	if err != nil {
		ownMCP := ""
		if server.Transport == inventory.MCPTransportHTTP {
			ownMCP = ownKnowledgeMCP(ctx, server.URL)
		}
		return nil, explainConnectError(err, server.URL, ownMCP)
	}
	defer session.Close()

	var tools []*mcp.Tool
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("列出工具失败: %w", err)
		}
		tools = append(tools, tool)
	}
	out := Classify(tools)
	if init := session.InitializeResult(); init != nil && init.ServerInfo != nil {
		out.Server = strings.TrimSpace(init.ServerInfo.Name + " " + init.ServerInfo.Version)
		if init.ServerInfo.Name == ownKnowledgeProduct {
			out.Notice = NoticeOwnKnowledge
		}
	}
	return out, nil
}

// ownKnowledgeProduct 是 SimpleOps 自家知识库平台的名字（/healthz 的 product、MCP 握手的 serverInfo.name）。
const ownKnowledgeProduct = "simpleops-knowledge"

// NoticeOwnKnowledge 表示登记的是 SimpleOps 自家知识库平台：页面提醒更推荐在“设定 › 知识库”里接，
// 按通用 MCP 接要在固定参数里带 project、environment。提醒文字由页面按界面语言显示。
const NoticeOwnKnowledge = "own_knowledge"

// explainConnectError 把常见的连接失败换成看得懂的说法，原始错误留在括号里方便排查。
// ownMCP 不为空表示地址指向自家知识库平台，值是它的 MCP 地址。
func explainConnectError(err error, rawURL, ownMCP string) error {
	msg := err.Error()
	var hint string
	switch {
	case strings.Contains(msg, "Unauthorized") || strings.Contains(msg, " 401"):
		hint = "对方要求认证，或者令牌不对（401）：在“认证”里加请求头 Authorization，勾“前面加 Bearer”，选存着令牌的凭据。"
	case strings.Contains(msg, "Forbidden") || strings.Contains(msg, " 403"):
		hint = "对方拒绝了这个令牌（403）：令牌没有这个权限，或者限定了别的范围。"
	case strings.Contains(msg, "Not Found") || strings.Contains(msg, " 404"):
		hint = "这个地址上没有 MCP 服务（404）：检查路径，很多服务的地址以 /mcp 结尾。"
	}
	if ownMCP != "" {
		hint += "这是 SimpleOps 知识库平台："
		if strings.TrimRight(strings.TrimSpace(rawURL), "/") != ownMCP {
			hint += "MCP 地址是 " + ownMCP + "；"
		}
		hint += "令牌在平台网页“设定 › 接口令牌”里发（sok_ 开头）。更推荐在“设定 › 知识库”里接。"
	}
	if hint == "" {
		return fmt.Errorf("连接失败: %w", err)
	}
	return fmt.Errorf("%s（连接失败: %w）", hint, err)
}

// ownKnowledgeMCP 看登记的地址是不是 SimpleOps 自家知识库平台：平台的 /healthz 不要登录，回答里 product 是 simpleops-knowledge。
// 是的话返回它的 MCP 地址（…/mcp），不是或看不出来（地址不对、超时）返回空。只用来给提醒，不影响连接本身。
// 请求的就是管理员填的那台机器，不带任何凭据，不跟随跳转。
func ownKnowledgeMCP(ctx context.Context, rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	base := strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/mcp")
	u.RawQuery, u.Fragment, u.User = "", "", nil
	u.Path = base + "/healthz"
	health := u.String()
	u.Path = base + "/mcp"
	mcpURL := u.String()

	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, health, nil)
	if err != nil {
		return ""
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var body struct {
		Product string `json:"product"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body) != nil || body.Product != ownKnowledgeProduct {
		return ""
	}
	return mcpURL
}

// Classify 按 MCP 规范的工具标注（annotations.readOnlyHint / destructiveHint）给出默认勾选建议。
//
// 只要服务给任何一个工具标了只读或破坏性，就认为它认真标注了：标了只读的建议勾选，其余都按会改东西处理。
// 服务完全没有标注时，退而按工具名猜（get_、list_、search_ 开头等），并在页面上提示“请确认”。
// 建议只是默认值，最终勾哪些由管理员决定；Agent 能调用的永远只有 allowed_tools 里列出的。
func Classify(tools []*mcp.Tool) *Probed {
	out := &Probed{Tools: []ProbedTool{}}
	for _, t := range tools {
		if a := t.Annotations; a != nil && (a.ReadOnlyHint || a.DestructiveHint != nil) {
			out.Annotated = true
			break
		}
	}
	for _, t := range tools {
		item := ProbedTool{Name: t.Name, Title: t.Title, Description: firstParagraph(t.Description)}
		if item.Title == "" && t.Annotations != nil {
			item.Title = t.Annotations.Title
		}
		a := t.Annotations
		switch {
		case a != nil && a.ReadOnlyHint:
			item.Hint, item.Suggested = "read_only", true
		case a != nil && a.DestructiveHint != nil && *a.DestructiveHint:
			item.Hint = "destructive"
		case out.Annotated:
			item.Hint = "modifies"
		case looksReadOnly(t.Name):
			item.Hint, item.Suggested = "name_read", true
		default:
			item.Hint = "name_other"
		}
		out.Tools = append(out.Tools, item)
	}
	return out
}

// readVerbs 是“看名字像只读”的动词：工具名的第一个词（按 _ - . 或驼峰分开）是其中之一。
var readVerbs = map[string]bool{
	"get": true, "list": true, "search": true, "read": true, "query": true, "find": true, "describe": true,
	"fetch": true, "show": true, "view": true, "count": true, "lookup": true, "inspect": true, "explain": true,
}

// looksReadOnly 按工具名猜是不是只读，例如 get_file_contents、listCommits、search。
func looksReadOnly(name string) bool {
	word := name
	if i := strings.IndexAny(name, "_-."); i >= 0 {
		word = name[:i]
	}
	for i, r := range word {
		if i > 0 && r >= 'A' && r <= 'Z' { // 驼峰：listCommits → list
			word = word[:i]
			break
		}
	}
	return readVerbs[strings.ToLower(word)]
}

// firstParagraph 只留工具说明的第一段，最多 300 字，页面上列表里看得过来。
func firstParagraph(text string) string {
	text = strings.TrimSpace(text)
	if i := strings.Index(text, "\n\n"); i >= 0 {
		text = text[:i]
	}
	if r := []rune(text); len(r) > 300 {
		text = string(r[:300]) + "…"
	}
	return text
}
