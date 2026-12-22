package record

import "testing"

// 样例按 SimpleOps v0.8.x 的 GET /api/v1/conversations/:id/messages 返回写（只留评测用到的字段）。
const sample = `{"messages":[
 {"id":1,"role":"user","content":"critical 告警多久要响应？"},
 {"id":2,"role":"assistant","content":"15 分钟内响应 [E1]。","model_name":"deepseek-flash","input_tokens":4100,"output_tokens":90,
  "steps":[{"call_id":"c1","tool":"search_knowledge","tool_label":"检索知识库","arguments":"{\"query\":\"critical 响应\"}","status":"ok","summary":"找到 3 段","evidence_ids":["E1"]}],
  "sources":{"items":[{"id":"E1","kind":"knowledge","title":"告警分级与响应","status":"ok","summary":"…","detail":"| critical | 15 分钟内响应 |",
    "knowledge":{"document_id":3,"version_no":1,"path":"/值班规范/告警分级与响应.md","outdated":true}}],"cited":["E1"]}},
 {"id":3,"role":"user","content":"那 warning 呢？"},
 {"id":4,"role":"assistant","content":"当天处理 [E1]。","stopped":true,"error":"已手动停止",
  "steps":[{"tool":"run_readonly_command","arguments":"not json","status":"denied"}],
  "sources":{"items":[{"id":"E1","kind":"knowledge","reused":true}],"cited":["E1"],"unknown_citations":["E7"]}},
 {"id":5,"role":"user","content":"还有吗？"}
]}`

func TestFromSimpleOps(t *testing.T) {
	turns, err := FromSimpleOps([]byte(sample), []float64{12.5, 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 3 {
		t.Fatalf("应该有 3 轮（最后一问没有答复），实际 %d", len(turns))
	}
	a := turns[0]
	if a.Question != "critical 告警多久要响应？" || a.Seconds != 12.5 || a.Tokens() != 4190 || a.Model != "deepseek-flash" {
		t.Fatalf("第一轮字段不对：%+v", a)
	}
	if len(a.ToolCalls) != 1 || a.ToolCalls[0].Arguments["query"] != "critical 响应" {
		t.Fatalf("步骤参数应该从 JSON 字符串解开：%+v", a.ToolCalls)
	}
	e := a.EvidenceByID("E1")
	if e == nil || e.Path != "/值班规范/告警分级与响应.md" || !e.Outdated {
		t.Fatalf("知识库证据的路径和“可能过期”要带上：%+v", e)
	}
	b := turns[1]
	if !b.Stopped || b.Error == "" || b.ToolCalls[0].RawArgs != "not json" || b.ToolCalls[0].Status != "denied" {
		t.Fatalf("第二轮的停止、错误、原样参数、被拒状态要保留：%+v", b)
	}
	if len(b.UnknownCitations) != 1 || !b.Evidence[0].Reused {
		t.Fatalf("不存在的编号和沿用标记要保留：%+v", b)
	}
	if turns[2].Answer != "" || turns[2].Question != "还有吗？" {
		t.Fatalf("没有答复的提问也要留下：%+v", turns[2])
	}
}

func TestRedact(t *testing.T) {
	secret := "glsa_0123456789abcdefghij"
	r := Record{Turns: []Turn{{
		Answer:    "令牌是 " + secret,
		ToolCalls: []ToolCall{{Arguments: map[string]any{"command": "echo " + secret}}},
		Evidence:  []Evidence{{Detail: "token=" + secret}},
	}}}
	if n := r.Redact(map[string]string{"/x": secret, "/short": "abc"}); n != 3 {
		t.Fatalf("应该隐去 3 处，实际 %d", n)
	}
	tt := r.Turns[0]
	if tt.Answer != "令牌是 "+RedactMark || tt.ToolCalls[0].Arguments["command"] != "echo "+RedactMark || tt.Evidence[0].Detail != "token="+RedactMark {
		t.Fatalf("隐去不完整：%+v", tt)
	}
}
