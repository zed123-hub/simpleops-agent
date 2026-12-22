package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// loadToolsTool 是 load_tools 工具：把目录里的工具标成已加载，从下一次调用模型起带上它们的完整说明（catalog.go）。
// 它不查任何东西，不留证据。
type loadToolsTool struct {
	ts *Toolset
}

// Info 返回工具说明。
func (t *loadToolsTool) Info(_ context.Context) (*schema.ToolInfo, error) {
	text := prompts.Tool(NameLoadTools, nil)
	params := map[string]any{
		"type":     "object",
		"required": []string{"names"},
		"properties": map[string]any{
			"names": map[string]any{
				"type":        "array",
				"description": text.Param("names"),
				"items":       map[string]any{"type": "string"},
			},
		},
	}
	return &schema.ToolInfo{
		Name:        NameLoadTools,
		Desc:        text.Desc,
		ParamsOneOf: schema.NewParamsOneOfByJSONSchema(inputSchema(params)),
	}, nil
}

// loadToolsResult 是 load_tools 返回给模型的内容。
type loadToolsResult struct {
	Loaded  []string `json:"loaded,omitempty"`  // 这次加载的
	Already []string `json:"already,omitempty"` // 本来就带着完整说明的
	Unknown []string `json:"unknown,omitempty"` // 本轮没有这个工具
}

// InvokableRun 加载工具。名字可以写完整名，也可以写 MCP 服务里的原名（只属于一个接入时）。
// 模型有时把几个名字写成一个逗号分隔的字符串，也照样拆开。
func (t *loadToolsTool) InvokableRun(_ context.Context, argumentsInJSON string, _ ...tool.Option) (string, error) {
	var in struct {
		Names any `json:"names"`
	}
	_ = json.Unmarshal([]byte(argumentsInJSON), &in)
	var res loadToolsResult
	for _, name := range splitNames(in.Names) {
		full, ok := t.ts.Resolve(name)
		switch {
		case !ok:
			res.Unknown = append(res.Unknown, name)
		case len(t.ts.MarkLoaded(full)) > 0:
			res.Loaded = append(res.Loaded, full)
		default:
			res.Already = append(res.Already, full)
		}
	}
	out := Output{Status: string(evidence.StatusOK), Data: res}
	switch {
	case len(res.Loaded) > 0:
		out.Summary = fmt.Sprintf("已加载 %d 个工具，下一步就能按完整说明调用：%s", len(res.Loaded), strings.Join(res.Loaded, "、"))
	case len(res.Already) > 0 && len(res.Unknown) == 0:
		out.Summary = "这些工具本来就带着完整说明，直接调用即可"
	default:
		out.Status = string(evidence.StatusError)
		out.Summary = "没有加载任何工具：名字要写系统提示词“按需加载的工具”里列出的完整名字"
	}
	if len(res.Unknown) > 0 {
		out.Summary += fmt.Sprintf("（本轮没有这些工具：%s）", strings.Join(res.Unknown, "、"))
	}
	raw, err := json.Marshal(out)
	return string(raw), err
}

// splitNames 把参数 names 整理成名字列表：数组、单个字符串、逗号或空白分隔的字符串都认。
func splitNames(v any) []string {
	var raw []string
	switch x := v.(type) {
	case string:
		raw = []string{x}
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok {
				raw = append(raw, s)
			}
		}
	}
	var names []string
	seen := map[string]bool{}
	for _, s := range raw {
		for _, name := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '，' || r == '、' || r == ' ' || r == '\n' }) {
			if name = strings.TrimSpace(name); name != "" && !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	return names
}
