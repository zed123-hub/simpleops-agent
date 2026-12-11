package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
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
	params := map[string]any{
		"type":     "object",
		"required": []string{"name"},
		"properties": map[string]any{
			"name": map[string]any{
				"type":        "string",
				"description": "要加载的技能名，必须是系统提示词“可按需加载的技能”里列出的名字",
				"enum":        names,
			},
		},
	}
	return &schema.ToolInfo{
		Name: NameLoadSkill,
		Desc: "加载一个技能：运维人员写好的某类问题的排查步骤。用户的问题和系统提示词“可按需加载的技能”里某个技能的适用场景相关时，" +
			"在调用其它工具之前先调用它取回全文，再按步骤用其它工具查证。技能本身不是证据，不能用来证明系统状态。",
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
