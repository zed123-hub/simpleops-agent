package chat

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/capability"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/skill"
)

// skillModel 是检查“设定”是否生效的假模型：
//   - 记下交给它的工具名和系统提示词；
//   - 第 1 次思考时调用 load_skill 加载 loadName；第 2 次给出最终答复。
type skillModel struct {
	loadName string
	tools    []string
	system   string
	calls    int
}

func (m *skillModel) WithTools(infos []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	m.tools = nil
	for _, info := range infos {
		m.tools = append(m.tools, info.Name)
	}
	return m, nil
}

func (m *skillModel) Generate(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	m.calls++
	// Eino 也可能在每次调用时通过选项传工具。
	if common := model.GetCommonOptions(nil, opts...); len(common.Tools) > 0 {
		m.tools = nil
		for _, info := range common.Tools {
			m.tools = append(m.tools, info.Name)
		}
	}
	if input[0].Role == schema.System {
		m.system = input[0].Content
	}
	if m.calls == 1 {
		call := schema.ToolCall{ID: "call_1", Type: "function", Function: schema.FunctionCall{
			Name: tools.NameLoadSkill, Arguments: fmt.Sprintf(`{"name":%q}`, m.loadName)}}
		return schema.AssistantMessage("", []schema.ToolCall{call}), nil
	}
	return schema.AssistantMessage("按技能查完了。", nil), nil
}

func (m *skillModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

// 资源管理里的工具开关和设定里的三层技能规则，在一轮对话里都要生效：
// 停用的工具不交给模型；文件夹默认技能全文进提示词；会话排除的技能不出现；其余技能可以按需加载；
// 用到的技能记进来源，但不占 E 编号（只用了技能时来源仍是“未知”）。
func TestAskAppliesToolSwitchesAndSkills(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	db := env.service.db
	caps := capability.NewService(db, env.service.inventory)
	skills := skill.NewService(db)
	env.service.settings = Settings{Capabilities: caps, Skills: skills}

	// 停用“执行只读命令”。
	if err := caps.Apply(ctx, env.scope, capability.Change{Kind: capability.KindBuiltinTool, Target: tools.NameRunCommand}); err != nil {
		t.Fatal(err)
	}
	// 三个技能：文件夹默认、按需加载、会话里排除。
	mk := func(name, content string) *skill.Skill {
		sk, err := skills.Create(ctx, skill.Input{Name: name, Description: name + "时用", Content: content})
		if err != nil {
			t.Fatal(err)
		}
		return sk
	}
	pinned := mk("磁盘排查", "第一步：查磁盘使用率 PINNED-CONTENT")
	auto := mk("Pod 重启排查", "第一步：看 Reason AUTO-CONTENT")
	excluded := mk("网络排查", "EXCLUDED-CONTENT")

	folder, _ := env.service.CreateFolder(ctx, env.actor, env.scope, "存储")
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	if _, err := env.service.MoveConversation(ctx, env.actor, conv.ID, folder.ID); err != nil {
		t.Fatal(err)
	}
	if err := skills.SetFolderSkills(ctx, folder.ID, []uint{pinned.ID, excluded.ID}); err != nil {
		t.Fatal(err)
	}
	if err := skills.SetConversationMode(ctx, conv.ID, excluded.ID, skill.ModeExclude); err != nil {
		t.Fatal(err)
	}

	m := &skillModel{loadName: auto.Name}
	env.service.runner = agent.NewRunner(agent.FixedModel(m, "skill"), false)
	reply, err := env.service.Ask(ctx, env.actor, conv.ID, "Pod 一直重启", (&eventLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range m.tools {
		if name == tools.NameRunCommand {
			t.Fatal("停用的工具不应交给模型")
		}
	}
	if !strings.Contains(strings.Join(m.tools, ","), tools.NameLoadSkill) {
		t.Fatalf("有可加载的技能时应提供 load_skill，得到 %v", m.tools)
	}
	if !strings.Contains(m.system, "PINNED-CONTENT") || !strings.Contains(m.system, "文件夹「存储」默认") {
		t.Fatal("文件夹默认技能的全文应写进提示词")
	}
	if !strings.Contains(m.system, "- Pod 重启排查：") || strings.Contains(m.system, "AUTO-CONTENT") {
		t.Fatal("按需加载的技能只应写名字和适用场景，不写全文")
	}
	if strings.Contains(m.system, "网络排查") || strings.Contains(m.system, "EXCLUDED-CONTENT") {
		t.Fatal("会话排除的技能不应出现在提示词里")
	}
	if !strings.Contains(m.system, "执行只读命令（run_readonly_command）") {
		t.Fatal("提示词里应说明哪些工具被管理员停用了")
	}

	got := reply.Sources.Skills
	if len(got) != 2 || got[0].How != evidence.SkillFromFolder || got[1].How != evidence.SkillFromAuto || got[1].Name != auto.Name {
		t.Fatalf("用到的技能应是文件夹默认 + 自动加载，得到 %+v", got)
	}
	if !reply.Sources.Unknown {
		t.Fatal("技能不是事实来源：只用了技能、没有任何查询时，来源应是“未知”")
	}

	// 删除会话时，会话上的技能设置一起删掉。
	if err := env.service.DeleteConversation(ctx, env.actor, conv.ID); err != nil {
		t.Fatal(err)
	}
	if modes, _ := skills.ConversationModes(ctx, conv.ID); len(modes) != 0 {
		t.Fatalf("会话删除后技能设置应清掉，得到 %v", modes)
	}
}
