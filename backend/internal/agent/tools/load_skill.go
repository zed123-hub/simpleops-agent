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

// 本文件是 load_skill 工具：让 Agent 按适用场景自己加载技能。
//
// 技能是运维人员在设定页面里写的“某类问题的排查步骤”（Markdown）。一个技能进入本轮对话有两种方式：
//
//  1. 固定加载：会话所在文件夹的默认技能、会话里指定的技能，全文直接写进系统提示词；
//  2. 自动匹配：其余启用的技能只把“名字 + 适用场景”写进提示词，模型觉得问题符合某个技能的场景时，
//     调用 load_skill 取回全文。这样技能多了也不会把提示词撑得太长。
//
// 两种方式用到的技能都会记进本轮的“用到的技能”，和来源一起显示。
// 技能只是排查思路，不是事实来源：它不产生 E 编号，也不能替代真实查询。

// SkillDoc 是一个可以加载的技能。
type SkillDoc struct {
	ID          uint
	Name        string
	Description string // 适用场景
	Content     string // Markdown 正文
	Version     int    // 第几版（记进“用到的技能”）
}

// loadSkillTool 是 load_skill 工具，只能加载本轮候选列表里的技能。
type loadSkillTool struct {
	rc     *runContext
	skills []SkillDoc
}

func newLoadSkillTool(rc *runContext, skills []SkillDoc) tool.BaseTool {
	return &loadSkillTool{rc: rc, skills: skills}
}

// Info 返回工具说明。参数 name 用枚举列出候选技能，模型只能从中选。
func (t *loadSkillTool) Info(_ context.Context) (*schema.ToolInfo, error) {
	names := make([]string, 0, len(t.skills))
	for _, s := range t.skills {
		names = append(names, s.Name)
	}
	text := prompts.Tool(NameLoadSkill, nil)
	params := map[string]any{
		"type":     "object",
		"required": []string{"name"},
		"properties": map[string]any{
			"name": map[string]any{
				"type":        "string",
				"description": text.Param("name"),
				"enum":        names,
			},
		},
	}
	return &schema.ToolInfo{
		Name:        NameLoadSkill,
		Desc:        text.Desc,
		ParamsOneOf: schema.NewParamsOneOfByJSONSchema(inputSchema(params)),
	}, nil
}

// InvokableRun 返回技能全文，并记进“用到的技能”。
func (t *loadSkillTool) InvokableRun(_ context.Context, argumentsInJSON string, _ ...tool.Option) (string, error) {
	var in struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal([]byte(argumentsInJSON), &in)
	name := strings.TrimSpace(in.Name)

	out := Output{Status: string(evidence.StatusError)}
	for _, s := range t.skills {
		if s.Name != name {
			continue
		}
		t.rc.recorder.UseSkill(evidence.SkillUse{ID: s.ID, Name: s.Name, Description: s.Description, How: evidence.SkillFromAuto, Version: s.Version})
		out = Output{
			Status:  string(evidence.StatusOK),
			Summary: fmt.Sprintf("已加载技能「%s」", s.Name),
			Data:    map[string]string{"name": s.Name, "content": s.Content},
		}
		// 技能正文里提到的、还只在目录里的工具一起加载（catalog.go），按技能的步骤查时不用再单独加载一步
		if added := t.rc.toolset.MarkLoaded(t.rc.toolset.Mentioned(s.Content)...); len(added) > 0 {
			out.Summary += "，技能里提到的工具已一起加载：" + strings.Join(added, "、")
		}
		break
	}
	if out.Status != string(evidence.StatusOK) {
		names := make([]string, 0, len(t.skills))
		for _, s := range t.skills {
			names = append(names, s.Name)
		}
		out.Summary = fmt.Sprintf("没有叫「%s」的技能，可以加载的有：%s", name, strings.Join(names, "、"))
	}
	raw, err := json.Marshal(out)
	return string(raw), err
}
