package agent

import (
	"reflect"
	"strings"
	"testing"
)

// 答完换证据编号（E3 → E1）：Agent 写的字、工具登记的编号都换，和答复的来源对得上；查询的参数和结果、人说的话、思考过程是当时的原文，不换。
// 换的是副本：再整理一次结果一样，不会把换过的 E1 再换成别的。
func TestFinishRewritesWhatAgentsWrote(t *testing.T) {
	recite := func(text string) string {
		return strings.NewReplacer("[E3]", "[E1]", "[E1]", "[E2]").Replace(text)
	}
	tr := NewTrace(nil)
	id := tr.Add(TraceNode{Kind: TraceAgent, Agent: "A1", Role: RoleSubAgent, Title: "核对 [E3]", Text: "派活 [E3]"})
	tr.Update(id, func(n *TraceNode) { n.Report = "报告 [E3]" })
	tr.Add(TraceNode{Kind: TraceTool, Agent: "A1", Tool: "query_logs", Arguments: `{"query":"a=~\"[E3]\""}`, Text: "日志 [E3]", Evidence: []string{"E3", "E5"}})
	tr.Add(TraceNode{Kind: TraceMessage, Agent: "A1", From: "A1", To: MainAgent, Text: "消息 [E3]"})
	tr.Add(TraceNode{Kind: TraceMessage, Agent: "A1", From: "user", To: "A1", Text: "人说的 [E3]"})
	tr.Add(TraceNode{Kind: TraceInterject, Agent: MainAgent, From: "user", To: MainAgent, Text: "插话 [E3]"})
	tr.Add(TraceNode{Kind: TraceModel, Agent: "A1", Reasoning: "思考 [E3]", Text: "输出 [E3]"})
	tr.Add(TraceNode{Kind: TraceTool, Agent: "A1", Tool: NameSendMessage, Arguments: `{"to":"main","text":"消息 [E3]"}`, Text: "已发给主管"})
	tr.Add(TraceNode{Kind: TraceNote, Agent: "A1", Tool: "query_logs", Arguments: `{"query":"a=~\"[E3]\""}`, Text: "这一轮查过"})
	before := tr.Nodes()

	renumbered, cited := map[string]string{"E3": "E1", "E1": "E2"}, map[string]bool{"E1": true}
	first := tr.Finish(renumbered, cited, recite)
	want := tr.Nodes()
	want[0].Title, want[0].Text, want[0].Report = "核对 [E1]", "派活 [E1]", "报告 [E1]"
	want[1].Evidence, want[1].Cited = []string{"E1"}, []string{"E1"} // E5 是没用上的沿用资料，来源里去掉了
	want[2].Text = "消息 [E1]"
	want[5].Text = "输出 [E1]"
	want[6].Arguments = `{"to":"main","text":"消息 [E1]"}`
	if !reflect.DeepEqual(first, want) {
		t.Fatalf("该换的要换、原文不动：\n%+v\n想要\n%+v", first, want)
	}
	if again := tr.Finish(renumbered, cited, recite); !reflect.DeepEqual(again, first) {
		t.Fatalf("再整理一次应一样：\n%+v\n第一次\n%+v", again, first)
	}
	if !reflect.DeepEqual(tr.Nodes(), before) {
		t.Fatalf("记录本身不能动：%+v", tr.Nodes())
	}
}
