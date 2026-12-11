package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// fakeLocal 模拟本地模型服务：兼容 OpenAI 的接口 + 各家自己的原生接口。
//   - kind 是 ollama / vllm / llamacpp / lmstudio，决定提供哪个原生接口；
//   - ctxLen 是服务报告的上下文长度；
//   - reply 是 /v1/chat/completions 返回的 message（JSON），为空时回“OK”；
//   - chatErr 不为空时 /v1/chat/completions 返回 400 和这段报错。
type fakeLocal struct {
	kind    string
	ctxLen  int
	caps    []string
	reply   string
	chatErr string
	calls   atomic.Int32
}

func (f *fakeLocal) start(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/chat/completions":
			f.calls.Add(1)
			if f.chatErr != "" {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprintf(w, `{"error":{"message":%q}}`, f.chatErr)
				return
			}
			msg := f.reply
			if msg == "" {
				msg = `{"role":"assistant","content":"OK"}`
			}
			fmt.Fprintf(w, `{"id":"1","object":"chat.completion","created":1,"model":"m",
				"choices":[{"index":0,"message":%s,"finish_reason":"stop"}],
				"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`, msg)
		case r.URL.Path == "/v1/models":
			if f.kind == "vllm" {
				fmt.Fprintf(w, `{"data":[{"id":"Qwen/Qwen3-8B","max_model_len":%d}]}`, f.ctxLen)
				return
			}
			fmt.Fprint(w, `{"data":[{"id":"qwen3:8b"}]}`)
		case f.kind == "ollama" && r.URL.Path == "/api/show":
			var req struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			caps, _ := json.Marshal(f.caps)
			fmt.Fprintf(w, `{"capabilities":%s,"model_info":{"general.architecture":"qwen3","qwen3.context_length":40960},
				"parameters":"temperature 0.6\nnum_ctx 2048"}`, caps)
		case f.kind == "ollama" && r.URL.Path == "/api/ps":
			fmt.Fprintf(w, `{"models":[{"name":"qwen3:8b","model":"qwen3:8b","context_length":%d}]}`, f.ctxLen)
		case f.kind == "llamacpp" && r.URL.Path == "/props":
			fmt.Fprintf(w, `{"default_generation_settings":{"n_ctx":%d}}`, f.ctxLen)
		case f.kind == "lmstudio" && strings.HasPrefix(r.URL.Path, "/api/v0/models/"):
			fmt.Fprintf(w, `{"id":"qwen3-8b","type":"llm","loaded_context_length":%d,"max_context_length":131072}`, f.ctxLen)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// 测试连接时查本地服务的上下文长度：够用就通过并记下来，太小（< 8k）不让保存，偏小给提醒。
func TestLocalRuntimeContextCheck(t *testing.T) {
	ctx := context.Background()
	db, dir := openTestDB(t)
	service := newTestService(t, db, dir)

	cases := []struct {
		kind, model string
		ctxLen      int
		ok          bool
		wantWarn    bool
		wantInError string
	}{
		{kind: "ollama", model: "qwen3:8b", ctxLen: 32768, ok: true},
		{kind: "ollama", model: "qwen3:8b", ctxLen: 4096, ok: false, wantInError: "OLLAMA_CONTEXT_LENGTH=32768"},
		{kind: "ollama", model: "qwen3:8b", ctxLen: 12288, ok: true, wantWarn: true},
		{kind: "vllm", model: "Qwen/Qwen3-8B", ctxLen: 4096, ok: false, wantInError: "--max-model-len 32768"},
		{kind: "vllm", model: "Qwen/Qwen3-8B", ctxLen: 40960, ok: true},
		{kind: "llamacpp", model: "any", ctxLen: 4096, ok: false, wantInError: "-c 32768"},
		{kind: "lmstudio", model: "qwen3-8b", ctxLen: 65536, ok: true},
	}
	for _, c := range cases {
		fake := &fakeLocal{kind: c.kind, ctxLen: c.ctxLen, caps: []string{"completion", "tools"}}
		server := fake.start(t)
		result := service.Test(ctx, Request{Provider: c.kind, BaseURL: server.URL + "/v1", Model: c.model})
		if result.OK != c.ok {
			t.Fatalf("%s 上下文 %d：OK 应为 %v，得到 %+v", c.kind, c.ctxLen, c.ok, result)
		}
		if c.ok && result.ContextWindow != c.ctxLen {
			t.Fatalf("%s：应记下查到的上下文长度 %d，得到 %d", c.kind, c.ctxLen, result.ContextWindow)
		}
		if c.wantInError != "" && !strings.Contains(result.Error, c.wantInError) {
			t.Fatalf("%s：报错里应说明怎么改（%q），得到 %q", c.kind, c.wantInError, result.Error)
		}
		if c.wantWarn != (len(result.Warnings) > 0) {
			t.Fatalf("%s 上下文 %d：提醒 %v", c.kind, c.ctxLen, result.Warnings)
		}
		if result.Runtime == nil || result.Runtime.ContextLength != c.ctxLen {
			t.Fatalf("%s：应返回查到的服务信息，得到 %+v", c.kind, result.Runtime)
		}
	}
}

// Ollama 报告模型不支持工具调用时不让保存；查不到上下文长度时提醒（手填了就不提醒）。
func TestOllamaCapabilitiesAndUnknownContext(t *testing.T) {
	ctx := context.Background()
	db, dir := openTestDB(t)
	service := newTestService(t, db, dir)

	noTools := (&fakeLocal{kind: "ollama", ctxLen: 32768, caps: []string{"completion", "vision"}}).start(t)
	result := service.Test(ctx, Request{Provider: "ollama", BaseURL: noTools.URL + "/v1", Model: "qwen3:8b"})
	if result.OK || !strings.Contains(result.Error, "不支持工具调用") {
		t.Fatalf("模型不支持工具调用时应不通过，得到 %+v", result)
	}

	// 老版本 Ollama：/api/ps 没有 context_length，/api/show 里 Modelfile 写了 num_ctx 2048 → 用它判断，不通过。
	old := (&fakeLocal{kind: "ollama", ctxLen: 0, caps: []string{"completion", "tools"}}).start(t)
	result = service.Test(ctx, Request{Provider: "ollama", BaseURL: old.URL + "/v1", Model: "qwen3:8b"})
	if result.OK || !strings.Contains(result.Error, "2048") {
		t.Fatalf("num_ctx 2048 应判为太小，得到 %+v", result)
	}

	// 原生接口都没有（例如前面套了别的网关）：能用，Ollama 提醒确认上下文长度；手填了就按手填的。
	plain := fakeOpenAINoKey(t)
	result = service.Test(ctx, Request{Provider: "ollama", BaseURL: plain.URL + "/v1", Model: "qwen3:8b"})
	if !result.OK || len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "OLLAMA_CONTEXT_LENGTH") {
		t.Fatalf("查不到上下文长度时应提醒，得到 %+v", result)
	}
	result = service.Test(ctx, Request{Provider: "ollama", BaseURL: plain.URL + "/v1", Model: "qwen3:8b", ContextWindow: 32768})
	if !result.OK || len(result.Warnings) != 0 || result.ContextWindow != 32768 {
		t.Fatalf("手填了上下文长度就不提醒，得到 %+v", result)
	}
	result = service.Test(ctx, Request{Provider: "vllm", BaseURL: plain.URL + "/v1", Model: "m", ContextWindow: 4096})
	if result.OK {
		t.Fatalf("手填的上下文长度太小也不通过，得到 %+v", result)
	}

	// 保存后上下文长度跟着模型走，对话时 Agent 能拿到。
	server := (&fakeLocal{kind: "ollama", ctxLen: 16384, caps: []string{"completion", "tools"}}).start(t)
	view, err := service.Create(ctx, Request{Provider: "ollama", BaseURL: server.URL + "/v1", Model: "qwen3:8b"})
	if err != nil {
		t.Fatal(err)
	}
	if view.ContextWindow != 16384 || !view.Local {
		t.Fatalf("保存的模型应带上下文长度和“本地”标记，得到 %+v", view)
	}
	if choice := service.Pick(view.ID); choice.ContextWindow != 16384 {
		t.Fatalf("Pick 应带上下文长度，得到 %d", choice.ContextWindow)
	}
	reloaded := newTestService(t, db, dir)
	if choice := reloaded.Pick(view.ID); choice.ContextWindow != 16384 {
		t.Fatalf("重启后应从数据库读回上下文长度，得到 %d", choice.ContextWindow)
	}
}

// fakeOpenAINoKey 是不校验 key、没有任何原生接口的兼容服务。
func fakeOpenAINoKey(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `{"id":"1","object":"chat.completion","created":1,"model":"m",
			"choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(server.Close)
	return server
}

// 各种本地服务的典型报错，后面要补一句“该改哪里”。
func TestExplainLocalErrors(t *testing.T) {
	ctx := context.Background()
	db, dir := openTestDB(t)
	service := newTestService(t, db, dir)
	cases := []struct{ provider, err, want string }{
		{"ollama", `registry.ollama.ai/library/gemma:2b does not support tools`, "带 tools 标签"},
		{"ollama", `model "qwen3:8b" not found, try pulling it first`, "ollama pull"},
		{"vllm", `"auto" tool choice requires --enable-auto-tool-choice and --tool-call-parser to be set`, "hermes"},
		{"llamacpp", `tools param requires --jinja flag`, "--jinja"},
		{"vllm", `This model's maximum context length is 4096 tokens. However, you requested 9000 tokens`, "--max-model-len"},
	}
	for _, c := range cases {
		server := (&fakeLocal{kind: c.provider, chatErr: c.err}).start(t)
		result := service.Test(ctx, Request{Provider: c.provider, BaseURL: server.URL + "/v1", Model: "m"})
		if result.OK || !strings.Contains(result.Error, c.err) || !strings.Contains(result.Error, c.want) {
			t.Fatalf("%s 报错 %q 应保留原文并说明 %q，得到 %q", c.provider, c.err, c.want, result.Error)
		}
	}
	// 连不上 127.0.0.1：提醒 127.0.0.1 指的是 SimpleOps 自己这台服务器。
	result := service.Test(ctx, Request{Provider: "ollama", BaseURL: "http://127.0.0.1:1/v1", Model: "qwen3:8b"})
	if result.OK || !strings.Contains(result.Error, "OLLAMA_HOST=0.0.0.0") {
		t.Fatalf("连不上本机地址时应说明监听地址，得到 %q", result.Error)
	}
}

// 本地模型把思考过程、工具调用写在正文里（非流式）。
func TestFixAssistantText(t *testing.T) {
	names := map[string]bool{"query_prometheus": true, "search_knowledge": true}

	msg := &schema.Message{Role: schema.Assistant, Content: "<think>\n先想想用户要什么\n</think>\n\n磁盘使用率 42%。"}
	fixAssistant(msg, names)
	if msg.Content != "磁盘使用率 42%。" || msg.ReasoningContent != "先想想用户要什么" {
		t.Fatalf("思考过程应挪出正文，得到 %+v", msg)
	}

	msg = &schema.Message{Role: schema.Assistant, Content: "思考到一半</think>答复"}
	fixAssistant(msg, names)
	if msg.Content != "答复" || msg.ReasoningContent != "思考到一半" {
		t.Fatalf("只有 </think> 时前面是思考过程，得到 %+v", msg)
	}

	msg = &schema.Message{Role: schema.Assistant, Content: "我先查一下。\n<tool_call>\n{\"name\": \"query_prometheus\", \"arguments\": {\"query\": \"up\"}}\n</tool_call>\n" +
		"<tool_call>{\"name\": \"search_knowledge\", \"arguments\": \"{\\\"query\\\":\\\"磁盘\\\"}\"}</tool_call>"}
	fixAssistant(msg, names)
	if len(msg.ToolCalls) != 2 || msg.Content != "我先查一下。" ||
		msg.ToolCalls[0].Function.Name != "query_prometheus" || msg.ToolCalls[0].Function.Arguments != `{"query": "up"}` ||
		msg.ToolCalls[1].Function.Arguments != `{"query":"磁盘"}` || *msg.ToolCalls[1].Index != 1 || msg.ToolCalls[0].ID == "" {
		t.Fatalf("正文里的 <tool_call> 应转成工具调用，得到 %+v", msg)
	}

	msg = &schema.Message{Role: schema.Assistant, Content: "```json\n{\"name\": \"query_prometheus\", \"parameters\": {\"query\": \"up\"}}\n```"}
	fixAssistant(msg, names)
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].Function.Arguments != `{"query": "up"}` || msg.Content != "" {
		t.Fatalf("整段正文是 JSON 工具调用时应转换，得到 %+v", msg)
	}

	// 不是本轮的工具、后面还有别的文字（在举例）、没有工具：都原样保留。
	for _, content := range []string{
		`<tool_call>{"name": "rm_rf", "arguments": {}}</tool_call>`,
		"格式是这样：<tool_call>{\"name\": \"query_prometheus\", \"arguments\": {}}</tool_call> 然后等结果。",
		`{"name": "query_prometheus", "value": 1}`,
	} {
		msg = &schema.Message{Role: schema.Assistant, Content: content}
		fixAssistant(msg, names)
		if len(msg.ToolCalls) != 0 || msg.Content != content {
			t.Fatalf("%q 不应当成工具调用，得到 %+v", content, msg)
		}
	}
	msg = &schema.Message{Role: schema.Assistant, Content: `{"name": "query_prometheus", "arguments": {}}`}
	fixAssistant(msg, nil)
	if len(msg.ToolCalls) != 0 {
		t.Fatal("本轮没有工具时不应转换")
	}
}

// 流式输出：任意切分都要得到同样的结果，普通文字照常边收边推。
func TestStreamFixer(t *testing.T) {
	names := map[string]bool{"query_prometheus": true}
	cases := []struct {
		in, content, reasoning, tool string
	}{
		{in: "<think>想一想</think>\n\n结论：正常。", content: "结论：正常。", reasoning: "想一想"},
		{in: "我先查一下。<tool_call>{\"name\":\"query_prometheus\",\"arguments\":{\"query\":\"up\"}}</tool_call>", content: "我先查一下。", tool: "query_prometheus"},
		{in: "  {\"name\":\"query_prometheus\",\"arguments\":{}}", tool: "query_prometheus"},
		{in: "{\"a\": 1} 是一个 JSON 例子", content: "{\"a\": 1} 是一个 JSON 例子"},
		{in: "比较 a<b 和 <to 的写法", content: "比较 a<b 和 <to 的写法"},
		{in: "<think>没想完", reasoning: "没想完"},
	}
	for _, c := range cases {
		for size := 1; size <= len(c.in); size++ {
			content, reasoning, tool := runFixer(names, c.in, size)
			if content != c.content || reasoning != c.reasoning || tool != c.tool {
				t.Fatalf("%q 每 %d 字节一片：得到正文 %q 思考 %q 工具 %q", c.in, size, content, reasoning, tool)
			}
		}
	}
}

func runFixer(names map[string]bool, in string, size int) (content, reasoning, tool string) {
	f := &streamFixer{names: names}
	var out []*schema.Message
	for i := 0; i < len(in); i += size {
		out = append(out, f.push(&schema.Message{Role: schema.Assistant, Content: in[i:min(i+size, len(in))]}))
	}
	if last := f.finish(); last != nil {
		out = append(out, last)
	}
	msg, err := schema.ConcatMessages(out)
	if err != nil {
		panic(err)
	}
	if len(msg.ToolCalls) > 0 {
		tool = msg.ToolCalls[0].Function.Name
	}
	return msg.Content, msg.ReasoningContent, tool
}

// 包装后的流：工具调用在最后一片给出，Agent 照样能识别；服务自己解析出工具调用时原样转发。
func TestLocalCompatStream(t *testing.T) {
	ctx := context.Background()
	inner := &scriptedModel{chunks: []string{"<tool", "_call>{\"name\":\"query_prometheus\",", "\"arguments\":{}}</tool_call>"}}
	compat, _ := newLocalCompat(inner).WithTools([]*schema.ToolInfo{{Name: "query_prometheus"}})
	sr, err := compat.Stream(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var chunks []*schema.Message
	for {
		c, err := sr.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		chunks = append(chunks, c)
	}
	msg, _ := schema.ConcatMessages(chunks)
	if len(msg.ToolCalls) != 1 || msg.Content != "" {
		t.Fatalf("流式的文字工具调用应转换，得到 %+v", msg)
	}

	native := &scriptedModel{native: true, chunks: []string{"<tool_call>"}}
	sr, _ = newLocalCompat(native).Stream(ctx, nil, model.WithTools([]*schema.ToolInfo{{Name: "query_prometheus"}}))
	chunks = nil
	for {
		c, err := sr.Recv()
		if err != nil {
			break
		}
		chunks = append(chunks, c)
	}
	msg, _ = schema.ConcatMessages(chunks)
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID != "native" {
		t.Fatalf("服务自己给出的工具调用应原样转发，得到 %+v", msg)
	}
}

// scriptedModel 按给定的分片流式输出；native 为 true 时第一片带一个真正的工具调用。
type scriptedModel struct {
	chunks []string
	native bool
}

func (m *scriptedModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	return &schema.Message{Role: schema.Assistant, Content: strings.Join(m.chunks, "")}, nil
}

func (m *scriptedModel) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	var msgs []*schema.Message
	for i, c := range m.chunks {
		msg := &schema.Message{Role: schema.Assistant, Content: c}
		if m.native && i == 0 {
			idx := 0
			msg.Content = ""
			msg.ToolCalls = []schema.ToolCall{{Index: &idx, ID: "native", Type: "function", Function: schema.FunctionCall{Name: "query_prometheus", Arguments: "{}"}}}
		}
		msgs = append(msgs, msg)
	}
	return schema.StreamReaderFromArray(msgs), nil
}

func (m *scriptedModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}
