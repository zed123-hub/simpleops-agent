package llm

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// 多步调用工具时的对话怎么转成 Responses 的 input：工具调用和工具结果靠 call_id 对上，推理内容原样带回。
func TestResponsesInputForToolLoop(t *testing.T) {
	assistant := &schema.Message{
		Role:    schema.Assistant,
		Content: "先查一下",
		ToolCalls: []schema.ToolCall{{ID: "call_1", Type: "function",
			Function: schema.FunctionCall{Name: "list_resources", Arguments: `{"kind":"host"}`}}},
		Extra: map[string]any{reasoningExtraKey: []string{`{"type":"reasoning","id":"rs_1","encrypted_content":"enc"}`}},
	}
	msgs := []*schema.Message{
		schema.SystemMessage("你是运维助手"),
		schema.UserMessage("有哪些服务器？"),
		assistant,
		schema.ToolMessage("vm-01", "call_1"),
	}
	m := newResponsesModel("http://x/v1", "k", "gpt-6.2-sol", http.DefaultClient, map[string]any{"reasoning_effort": "low"})
	payload, err := m.buildRequest(msgs, model.GetCommonOptions(&model.Options{}, someTools), true)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(payload)
	var got struct {
		Input     []map[string]any `json:"input"`
		Tools     []map[string]any `json:"tools"`
		Reasoning map[string]any   `json:"reasoning"`
		Store     *bool            `json:"store"`
		Stream    bool             `json:"stream"`
		Include   []string         `json:"include"`
		Effort    any              `json:"reasoning_effort"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := []string{"system", "user", "reasoning", "assistant", "function_call", "function_call_output"}
	if len(got.Input) != len(want) {
		t.Fatalf("input 条目数不对：%s", raw)
	}
	for i, item := range got.Input {
		kind, _ := item["type"].(string)
		if kind == "" {
			kind, _ = item["role"].(string)
		}
		if kind != want[i] {
			t.Fatalf("第 %d 条应是 %s，得到 %v", i, want[i], item)
		}
	}
	if got.Input[4]["call_id"] != "call_1" || got.Input[5]["call_id"] != "call_1" || got.Input[5]["output"] != "vm-01" {
		t.Fatalf("工具调用和结果要靠 call_id 对上：%v %v", got.Input[4], got.Input[5])
	}
	if got.Input[2]["encrypted_content"] != "enc" {
		t.Fatalf("推理内容应原样带回：%v", got.Input[2])
	}
	if got.Reasoning["effort"] != "low" || got.Effort != nil {
		t.Fatalf("reasoning_effort 应换成 reasoning.effort：%s", raw)
	}
	if got.Store == nil || *got.Store || !got.Stream || len(got.Include) != 1 || len(got.Tools) != 1 || got.Tools[0]["name"] != "connection_check" {
		t.Fatalf("store/stream/include/tools 不对：%s", raw)
	}
}

func TestResponsesOutputToMessage(t *testing.T) {
	body := responsesBody{}
	raw := `{"status":"completed","output":[
		{"type":"reasoning","id":"rs_1","encrypted_content":"enc"},
		{"type":"function_call","id":"fc_1","call_id":"call_1","name":"list_resources","arguments":"{}"},
		{"type":"function_call","id":"fc_2","call_id":"call_2","name":"run_command","arguments":"{\"cmd\":\"df -h\"}"}],
		"usage":{"input_tokens":100,"output_tokens":20,"total_tokens":120}}`
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	msg, err := body.toMessage(true)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.ToolCalls) != 2 || msg.ToolCalls[1].ID != "call_2" || *msg.ToolCalls[1].Index != 1 || msg.ResponseMeta.FinishReason != "tool_calls" {
		t.Fatalf("工具调用转换不对：%+v", msg)
	}
	if msg.ResponseMeta.Usage.PromptTokens != 100 || msg.ResponseMeta.Usage.CompletionTokens != 20 {
		t.Fatalf("用量转换不对：%+v", msg.ResponseMeta.Usage)
	}
	if r, ok := msg.Extra[reasoningExtraKey].([]string); !ok || len(r) != 1 || !strings.Contains(r[0], "enc") {
		t.Fatalf("推理内容应存进 Extra：%v", msg.Extra)
	}

	failed := responsesBody{}
	_ = json.Unmarshal([]byte(`{"status":"failed","error":{"code":"server_error","message":"boom"}}`), &failed)
	if _, err := failed.toMessage(true); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("失败的响应应返回错误，得到 %v", err)
	}
}

func TestResponsesStreamErrorEvent(t *testing.T) {
	reader, writer := schema.Pipe[*schema.Message](4)
	go func() {
		defer writer.Close()
		err := readResponsesStream(strings.NewReader(
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"部分\"}\n\n"+
				"event: error\ndata: {\"type\":\"error\",\"message\":\"rate limited\"}\n\n"), writer)
		if err != nil {
			writer.Send(nil, err)
		}
	}()
	first, err := reader.Recv()
	if err != nil || first.Content != "部分" {
		t.Fatalf("应先收到文字增量，得到 %v %v", first, err)
	}
	if _, err := reader.Recv(); err == nil || !strings.Contains(err.Error(), "rate limited") {
		t.Fatalf("应收到错误事件，得到 %v", err)
	}
}

// tool_choice 指定一个工具（第一步强制查知识库）写成 Responses 的 {"type":"function","name":…}；没指定时不写。
func TestResponsesToolChoice(t *testing.T) {
	m := newResponsesModel("https://api.example.com/v1", "k", "gpt", http.DefaultClient, nil)
	tools := model.WithTools([]*schema.ToolInfo{{Name: "search_knowledge"}, {Name: "list_resources"}})
	payload, err := m.buildRequest(nil, model.GetCommonOptions(&model.Options{}, tools,
		model.WithToolChoice(schema.ToolChoiceForced, "search_knowledge")), false)
	if err != nil {
		t.Fatal(err)
	}
	choice, ok := payload["tool_choice"].(map[string]any)
	if !ok || choice["type"] != "function" || choice["name"] != "search_knowledge" {
		t.Fatalf("应该指定 search_knowledge：%#v", payload["tool_choice"])
	}
	payload, _ = m.buildRequest(nil, model.GetCommonOptions(&model.Options{}, tools), false)
	if _, has := payload["tool_choice"]; has {
		t.Fatal("没指定时不写 tool_choice")
	}
}
