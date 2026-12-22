package tools

import (
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// 本文件是“按需带工具说明”（rc.12，docs/design/29-按需带工具说明.md）。
//
// 接的 MCP 工具一多，每次调用模型都带上全部工具的完整说明（名字、说明、参数结构），光这一块就上万 token：
// 演示环境接了 46 个 MCP 工具时，一次故障调查第一次调用模型就约 2 万 token。所以本轮 MCP 工具超过
// agent.tool_catalog.over 个时（UseCatalog）：
//
//   - 内置工具和开头预选的 MCP 工具照常带完整说明；
//   - 其余 MCP 工具只在系统提示词里列一份目录：按接入分组，每个一行，名字 + MCP 服务自己写的说明的第一句；
//   - 模型要用目录里的工具时调用 load_tools，从下一次调用模型起带上它们的完整说明（只加不减）。
//     模型直接调用了目录里的工具（照目录猜参数）也照样执行，之后同样带上完整说明，参数不对时它能看着改。
//
// 开头预选哪些由对话服务决定（技能里提到的工具、按过去的调查学到的工具，见 toolhabit 包）；
// load_skill 加载的技能正文里提到的工具也会自动加载。
// 全部工具照常注册进 Eino 的工具节点，只是每次调用模型前（agent 包的 toolSelector）按 Sent 筛掉还没加载的说明。

// NameLoadTools 是加载目录里工具的完整说明的工具。
const NameLoadTools = "load_tools"

// catalogBriefRunes 是目录里每个工具的说明最多多少字（取 MCP 服务写的说明的第一句）。
const catalogBriefRunes = 80

// CatalogEntry 是目录里的一个工具。
type CatalogEntry struct {
	Name  string // 交给模型的工具名，例如 mcp_k8s__pods_get
	Brief string // 一句话说明
}

// CatalogGroup 是目录里一个 MCP 接入下的工具。
type CatalogGroup struct {
	Server   string // 接入名，例如“Kubernetes”
	ServerID string // 接入 ID，例如 k8s
	Tools    []CatalogEntry
}

// selection 记着本轮哪些工具只在目录里、哪些已经加载。同一轮里模型输出中断、接着问时还是这一份（Toolset 共用）。
type selection struct {
	mu       sync.Mutex
	deferred map[string]bool // 只在目录里的工具
	loaded   []string        // 已经加载的目录里的工具，按加载顺序
}

// UseCatalog 在本轮 MCP 工具超过 over 个时启用目录：preload 里的 MCP 工具（加上固定加载的技能正文里提到的）
// 照常带完整说明，其余只进目录，并加上 load_tools 工具。over 为 0 或 MCP 工具不多时什么都不做、返回 false
// （全部工具照常带完整说明）。只能在把工具交给 Agent 之前调用一次。
func (ts *Toolset) UseCatalog(over int, preload []evidence.ToolUse) bool {
	if over <= 0 || len(ts.mcp) <= over || ts.sel != nil {
		return false
	}
	var picks []evidence.ToolUse
	for _, sk := range ts.pinned {
		for _, name := range ts.mentioned(sk.Content) {
			picks = append(picks, evidence.ToolUse{Name: name, How: evidence.ToolFromSkill, Why: "技能「" + sk.Name + "」"})
		}
	}
	picks = append(picks, preload...)
	keep := map[string]bool{}
	for _, p := range picks {
		full, ok := ts.Resolve(p.Name)
		if !ok || keep[full] {
			continue
		}
		keep[full] = true
		p.Name, p.Label = full, ts.Label(full)
		ts.Preloaded = append(ts.Preloaded, p)
	}
	sel := &selection{deferred: map[string]bool{}}
	var groups []CatalogGroup
	for _, t := range ts.mcp {
		if keep[t.name] {
			continue
		}
		sel.deferred[t.name] = true
		if n := len(groups); n == 0 || groups[n-1].ServerID != t.server.ID {
			groups = append(groups, CatalogGroup{Server: t.server.Name, ServerID: t.server.ID})
		}
		g := &groups[len(groups)-1]
		g.Tools = append(g.Tools, CatalogEntry{Name: t.name, Brief: briefOf(t.tool.Description, toolTitle(t.tool))})
	}
	if len(sel.deferred) == 0 {
		ts.Preloaded = nil
		return false
	}
	ts.sel, ts.Catalog = sel, groups
	ts.Tools = append(ts.Tools, &loadToolsTool{ts: ts})
	ts.labels[NameLoadTools] = builtinLabels[NameLoadTools]
	return true
}

// ToolUses 返回本轮带了完整说明的 MCP 工具（开头预选的 + 模型加载的），记进答复的来源（evidence.SourceReport.Tools）。
// 没启用目录时为空。
func (ts *Toolset) ToolUses() []evidence.ToolUse {
	if !ts.CatalogActive() {
		return nil
	}
	uses := append([]evidence.ToolUse(nil), ts.Preloaded...)
	for _, name := range ts.Loaded() {
		uses = append(uses, evidence.ToolUse{Name: name, Label: ts.Label(name), How: evidence.ToolFromLoaded})
	}
	return uses
}

// CatalogActive 返回本轮是否启用了目录。
func (ts *Toolset) CatalogActive() bool { return ts != nil && ts.sel != nil }

// Sent 返回这次调用模型时要不要带上工具 name 的完整说明：没启用目录、不在目录里、或已经加载的都带。
func (ts *Toolset) Sent(name string) bool {
	if ts == nil || ts.sel == nil {
		return true
	}
	ts.sel.mu.Lock()
	defer ts.sel.mu.Unlock()
	return !ts.sel.deferred[name]
}

// MarkLoaded 把目录里的工具标成已加载（之后每次调用都带完整说明），返回这次新加载的。
// 不在目录里的（本来就带着、或不认识的）忽略。
func (ts *Toolset) MarkLoaded(names ...string) []string {
	if ts == nil || ts.sel == nil {
		return nil
	}
	ts.sel.mu.Lock()
	defer ts.sel.mu.Unlock()
	var added []string
	for _, name := range names {
		if ts.sel.deferred[name] {
			delete(ts.sel.deferred, name)
			ts.sel.loaded = append(ts.sel.loaded, name)
			added = append(added, name)
		}
	}
	return added
}

// Loaded 返回本轮从目录里加载了的工具，按加载顺序。
func (ts *Toolset) Loaded() []string {
	if ts == nil || ts.sel == nil {
		return nil
	}
	ts.sel.mu.Lock()
	defer ts.sel.mu.Unlock()
	return append([]string(nil), ts.sel.loaded...)
}

// MCPToolNames 返回本轮可用的 MCP 工具名（交给模型的名字），按接入的登记顺序。
func (ts *Toolset) MCPToolNames() []string {
	names := make([]string, 0, len(ts.mcp))
	for _, t := range ts.mcp {
		names = append(names, t.name)
	}
	return names
}

// Resolve 把工具名换成交给模型的完整名字：认完整名（mcp_k8s__pods_get），也认 MCP 服务里的原名（pods_get），
// 原名在几个接入里都有时不认（分不清是哪个）。技能、学到的记录里写原名，换了接入 ID 也能用。
func (ts *Toolset) Resolve(name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", false
	}
	found := ""
	for _, t := range ts.mcp {
		if t.name == name {
			return t.name, true
		}
		if t.tool.Name == name {
			if found != "" {
				return "", false
			}
			found = t.name
		}
	}
	return found, found != ""
}

// mentionMinRunes 是在文字里认 MCP 原名时，原名最短多少字：太短的（get、list）在正文里到处都是，容易认错。
const mentionMinRunes = 6

// Mentioned 找出一段文字（例如技能正文）里提到的目录里的工具：写了完整名，或者写了够长、只属于一个接入的原名。
// 原名要前后都不是字母、数字、下划线才算（pods_get 不会从 pods_get_logs 里认出来）。
func (ts *Toolset) Mentioned(text string) []string {
	if ts == nil || ts.sel == nil {
		return nil
	}
	return ts.mentioned(text)
}

// mentioned 是 Mentioned 的实现，不管有没有启用目录（启用目录时找固定加载的技能里提到的工具也用它）。
func (ts *Toolset) mentioned(text string) []string {
	if text == "" {
		return nil
	}
	var found []string
	seen := map[string]bool{}
	for _, t := range ts.mcp {
		hit := containsWord(text, t.name)
		if !hit && utf8.RuneCountInString(t.tool.Name) >= mentionMinRunes {
			if full, ok := ts.Resolve(t.tool.Name); ok && full == t.name {
				hit = containsWord(text, t.tool.Name)
			}
		}
		if hit && !seen[t.name] {
			seen[t.name] = true
			found = append(found, t.name)
		}
	}
	return found
}

// containsWord 判断 text 里有没有完整的 word（前后不是字母、数字、下划线、连字符）。
func containsWord(text, word string) bool {
	for start := 0; ; {
		i := strings.Index(text[start:], word)
		if i < 0 {
			return false
		}
		i += start
		before, _ := utf8.DecodeLastRuneInString(text[:i])
		after, _ := utf8.DecodeRuneInString(text[i+len(word):])
		if !isNameRune(before) && !isNameRune(after) {
			return true
		}
		start = i + len(word)
	}
}

func isNameRune(r rune) bool {
	return r != utf8.RuneError && (r == '_' || r == '-' || r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)))
}

// sentenceEnd 匹配一句话的结尾：中文句号、问号、感叹号，或者英文句点后面跟空白。
var sentenceEnd = regexp.MustCompile(`[。！？；\n]|[.!?;](\s|$)`)

// briefOf 取 MCP 工具说明的第一句当目录里的一句话说明，没有说明时用标题。
func briefOf(desc, title string) string {
	desc = strings.TrimSpace(desc)
	if desc == "" {
		return title
	}
	if loc := sentenceEnd.FindStringIndex(desc); loc != nil && loc[0] > 0 {
		desc = desc[:loc[0]]
	}
	return truncate(oneLine(desc), catalogBriefRunes)
}
