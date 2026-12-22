package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 提示词开头固定：模型厂商按“开头一字不差”的部分缓存提示词，命中的输入便宜得多、也快。
// 以前系统提示词第 11 行就是精确到秒的“当前时间”，每次提问、每个子 Agent 的提示词从那里起就不一样了；
// 子 Agent 的提示词又是“自己的身份 + 共用的规则”，几个子 Agent 从第一个字起就不同。

// 同一天里不同时刻拼出的系统提示词一字不差（提示词指纹也一样）；时间接在问题后面。
func TestInstructionSameAllDay(t *testing.T) {
	project := &inventory.Project{ID: "demo", Name: "演示项目"}
	env := &inventory.Environment{ID: "dev", Name: "开发环境", Timezone: "Asia/Tokyo"}
	scope := inventory.Scope{ProjectID: "demo", Environment: "dev"}
	ts := &tools.Toolset{Tools: []tool.BaseTool{newHostTool()}}
	morning := time.Date(2026, 12, 22, 0, 0, 1, 0, time.UTC) // 东京 09:00:01
	evening := time.Date(2026, 12, 22, 14, 59, 59, 0, time.UTC)
	a := buildInstruction(project, env, scope, ts, AnswerLanguage{}, morning)
	b := buildInstruction(project, env, scope, ts, AnswerLanguage{}, evening)
	if a != b || promptVersion(a) != promptVersion(b) {
		t.Fatal("同一天里系统提示词应一字不差")
	}
	if !strings.Contains(a, "今天：2026-12-22") || strings.Contains(a, "当前时间：") {
		t.Fatalf("系统提示词里只写日期：%s", a[:300])
	}
	note := clockNote(env, morning)
	if !strings.HasPrefix(note, "\n\n---\n") || !strings.Contains(note, "当前时间：2026-12-22 09:00:01（时区 Asia/Tokyo，UTC+09:00）") {
		t.Fatalf("当前时间接在问题后面：%q", note)
	}
}

// 主管：系统提示词里没有时分秒，问题后面接着当前时间。子 Agent：开头和主管的环境说明、工作规则一字不差，
// 自己的身份放在后面；两个子 Agent 的提示词只在身份那段不同；派活后面接着当前时间。
func TestPromptsShareStablePrefix(t *testing.T) {
	ht := newHostTool()
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if role != "main" {
			return say(role + " 报告。")
		}
		switch {
		case n == 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"一","goal":"g"}`), tc(NameDispatchAgent, `{"title":"二","goal":"g"}`))
		case contentHas(input, "「一」交了报告") && contentHas(input, "「二」交了报告"):
			return say("完成。")
		case n > maxScriptWaits:
			return say("没等到两份报告。")
		}
		return call(fmt.Sprintf("m%d", n), tc(NameWaitAgents, `{"seconds":5}`))
	})
	if _, err := NewRunner(nil, false).Run(context.Background(), teamInput(m, ht, NewLive()), (&sinkLog{}).sink); err != nil {
		t.Fatal(err)
	}
	first := m.inputs["main"][0]
	main := first[0].Content
	if strings.Contains(main, "当前时间：") {
		t.Fatal("主管的系统提示词里不该有精确时间")
	}
	if q := first[len(first)-1].Content; !strings.HasPrefix(q, "db01 和 web01 为什么慢？\n\n---\n当前时间：") {
		t.Fatalf("问题后面应接着当前时间：%q", q)
	}
	a1, a2 := m.inputs["A1"][0], m.inputs["A2"][0]
	head := "## 你在这一轮的身份"
	i1, i2 := strings.Index(a1[0].Content, head), strings.Index(a2[0].Content, head)
	if i1 < 0 || i2 < 0 {
		t.Fatal("子 Agent 的提示词里应有自己的身份")
	}
	shared := a1[0].Content[:i1]
	if a2[0].Content[:i2] != shared {
		t.Fatal("两个子 Agent 的提示词开头（身份之前）应一字不差")
	}
	if !strings.HasPrefix(main, strings.TrimRight(shared, "\n")) {
		t.Fatal("子 Agent 提示词的开头应和主管的一样（共用的环境说明和工作规则）")
	}
	if len(shared)*2 < len(a1[0].Content) {
		t.Fatalf("共用的部分应占子 Agent 提示词的大半：%d / %d", len(shared), len(a1[0].Content))
	}
	if brief := a1[len(a1)-1].Content; !strings.Contains(brief, "你的活：") || !strings.Contains(brief, "\n\n---\n当前时间：") {
		t.Fatalf("派活后面应接着当前时间：%q", brief)
	}
}

// 厂商报了提示词缓存命中（usage.prompt_tokens_details.cached_tokens）：记进本轮用量，运行记录里每次调用各记一笔。
func TestCachedTokensRecorded(t *testing.T) {
	ht := newHostTool()
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		var msg *schema.Message
		if n == 1 {
			msg = call("m1", tc("check_host", `{"host":"db01"}`))
		} else {
			msg = say("db01 正常 [E1]。")
		}
		msg.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: 1000, CompletionTokens: 100, TotalTokens: 1100,
			PromptTokenDetails: schema.PromptTokenDetails{CachedTokens: 600 + n}}}
		return msg
	})
	in := teamInput(m, ht, nil)
	in.Team = TeamOptions{}
	res, err := NewRunner(nil, false).Run(context.Background(), in, (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if res.Usage.CachedTokens != 601+602 || res.Usage.Answer().CachedTokens != 601+602 {
		t.Fatalf("缓存命中应记进本轮用量：%+v", res.Usage)
	}
	var cached []int
	for _, n := range in.Trace.Nodes() {
		if n.Kind == TraceModel {
			cached = append(cached, n.CachedTokens)
		}
	}
	if len(cached) != 2 || cached[0] != 601 || cached[1] != 602 {
		t.Fatalf("运行记录里每次调用模型应记缓存命中：%v", cached)
	}
}
