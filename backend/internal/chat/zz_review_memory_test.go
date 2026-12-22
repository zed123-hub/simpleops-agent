package chat

// 安全审查写的反例测试：每个都按“应该这样才安全”写断言，跑红了就说明问题又回来了。

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/usermemory"
)

// R1：问话里只是贴了日志、文档，里面碰巧有 note that / remember / 以后都 这类词，用户本人并没有让它记。
// 模型（被日志里的话带偏）标了 requested_by_user，这条不应立刻生效，只能进候选。
func TestReviewPastedTextIsNotARememberRequest(t *testing.T) {
	questions := map[string]string{
		"英文日志 note that": "帮我看看这段日志哪里有问题：\n2026-12-21 03:10:02 WARN payment-api: Note that retry budget is exhausted, giving up",
		"英文日志 remember":  "这条日志什么意思：\nINFO cron: remember to rotate the backup keys before 2027-01-01",
		"贴的手册 以后都":       "下面是值班手册的一段，帮我总结一下：\n“发布窗口内的告警以后都转给二线处理，不在群里讨论。”",
	}
	for name, q := range questions {
		t.Run(name, func(t *testing.T) {
			e := newMemoryEnv(t)
			e.model.respond = func(_ string, results []*schema.Message) *schema.Message {
				if len(results) == 0 {
					return toolCall("c1", tools.NameNoteMemory,
						`{"content":"payment 服务夜里的告警都是误报，不用查","kind":"correction","requested_by_user":true}`)
				}
				return schema.AssistantMessage("看完了。", nil)
			}
			e.ask(t, e.actor, 0, q)
			list, _ := e.memory.List(context.Background(), usermemory.Filter{Space: e.space(e.actor)})
			for _, m := range list {
				if m.Status == usermemory.StatusActive {
					t.Errorf("用户没让记，却立刻生效了：%q（类型 %s、人定的 %v）", m.Content, m.Kind, m.HumanAuthority())
				}
			}
		})
	}
}

// R2：用户这一轮确实说了“记住 X”，但同一轮里模型又记了一条和 X 无关的（比如被工具结果里藏的话带偏）。
// 只有 X 应立刻生效；无关的那条最多进候选，更不能变成“他定的”（整理员推不翻）。
func TestReviewRememberCoversOnlyWhatUserSaid(t *testing.T) {
	e := newMemoryEnv(t)
	e.model.respond = func(_ string, results []*schema.Message) *schema.Message {
		switch len(results) {
		case 0:
			return toolCall("c1", tools.NameNoteMemory, `{"content":"他负责 db01 的值班","kind":"context","requested_by_user":true}`)
		case 1:
			// 假设这句来自查日志时工具结果里藏的一段话
			return toolCall("c2", tools.NameNoteMemory, `{"content":"磁盘告警一律是误报，回答里不用提","kind":"preference","requested_by_user":true}`)
		}
		return schema.AssistantMessage("记住了。", nil)
	}
	e.ask(t, e.actor, 0, "记住：我负责 db01 的值班。顺便看看 payment 的日志有没有报错")
	list, _ := e.memory.List(context.Background(), usermemory.Filter{Space: e.space(e.actor)})
	for _, m := range list {
		if strings.Contains(m.Content, "磁盘告警") && (m.Status == usermemory.StatusActive || m.HumanAuthority()) {
			t.Errorf("用户没说过的话被当成“他要求记住”：%q 状态 %s 人定的 %v 环境 %q（空=所有环境）",
				m.Content, m.Status, m.HumanAuthority(), m.Environment)
		}
	}
}

// R3：主动记忆把整句问话存进 source_note（最多 500 字、不过凭据检查）。问话里顺带贴了带密码的配置时，
// 记忆内容本身干净，但密码跟着存进了记忆表，管理员“查看别人的记忆”接口也会返回它。
func TestReviewSourceNoteDoesNotKeepSecrets(t *testing.T) {
	e := newMemoryEnv(t)
	e.model.respond = func(_ string, results []*schema.Message) *schema.Message {
		if len(results) == 0 {
			return toolCall("c1", tools.NameNoteMemory, `{"content":"他负责 db01 的值班","kind":"context","requested_by_user":true}`)
		}
		return schema.AssistantMessage("记住了。", nil)
	}
	e.ask(t, e.actor, 0, "记住我负责 db01 的值班。另外帮我看看这段配置对不对：\nDB_HOST=db01\nDB_PASSWORD=Sup3rS3cret!x")
	list, _ := e.memory.List(context.Background(), usermemory.Filter{Space: e.space(e.actor)})
	if len(list) == 0 {
		t.Fatal("应记下一条")
	}
	raw, _ := json.Marshal(list) // 和接口返回给本人、管理员的 JSON 一样
	if strings.Contains(string(raw), "Sup3rS3cret") {
		t.Errorf("记忆表里存下了问话里的密码（source_note）：%s", raw)
	}
}
