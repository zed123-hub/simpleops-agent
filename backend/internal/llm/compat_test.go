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

	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
)

// fakeOpenAIPlatform 模拟 OpenAI 两个新模型的限制，报错原文照抄真实接口（2026-12-08 实测）：
//   - gpt-6-luna：Chat Completions 带工具时必须 reasoning_effort=none；
//   - gpt-6.2-sol：Chat Completions 带工具不行、也不接受 none，只能走 /v1/responses。
//
// /v1/responses 会检查请求格式（store=false、不能有 reasoning_effort、工具是扁平的 function 定义）。
type fakeOpenAIPlatform struct {
	server    *httptest.Server
	rejected  atomic.Int32 // Chat Completions 被拒的次数
	responses atomic.Int32 // Responses 接口被调用的次数
}

func newFakeOpenAIPlatform(t *testing.T) *fakeOpenAIPlatform {
	t.Helper()
	f := &fakeOpenAIPlatform{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		reject := func(msg string) {
			f.rejected.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"error":{"message":%q,"type":"invalid_request_error"}}`, msg)
		}
		modelID, _ := body["model"].(string)
		_, hasTools := body["tools"]
		switch r.URL.Path {
		case "/v1/chat/completions":
			toolsMsg := "Function tools with reasoning_effort are not supported for " + modelID +
				" in /v1/chat/completions. To use function tools, use /v1/responses or set reasoning_effort to 'none'."
			switch {
			case modelID == "gpt-6.2-sol" && body["reasoning_effort"] == "none":
				reject("Unsupported value: 'reasoning_effort' does not support 'none' with this model. Supported values are: 'low', 'medium', 'high', and 'xhigh'.")
				return
			case hasTools && body["reasoning_effort"] != "none" && strings.HasPrefix(modelID, "gpt-6"):
				reject(toolsMsg)
				return
			}
			fmt.Fprint(w, `{"id":"1","object":"chat.completion","created":1,"model":"m",
				"choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}]}`)
		case "/v1/responses":
			f.responses.Add(1)
			if _, bad := body["reasoning_effort"]; bad {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"message":"Unknown parameter: 'reasoning_effort'."}}`)
				return
			}
			if body["store"] != false {
				t.Errorf("Responses 请求应带 store=false，得到 %v", body["store"])
			}
			if tools, _ := body["tools"].([]any); len(tools) > 0 {
				if tool := tools[0].(map[string]any); tool["type"] != "function" || tool["name"] == nil || tool["parameters"] == nil {
					t.Errorf("Responses 的工具定义格式不对：%v", tool)
				}
			}
			output := `[{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"enc-abc"},
				{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"OK"}]}]`
			usage := `{"input_tokens":12,"output_tokens":3,"total_tokens":15}`
			if body["stream"] == true {
				w.Header().Set("Content-Type", "text/event-stream")
				for _, ev := range []string{
					`{"type":"response.created","response":{"status":"in_progress"}}`,
					`{"type":"response.output_text.delta","delta":"O"}`,
					`{"type":"response.output_text.delta","delta":"K"}`,
					`{"type":"response.completed","response":{"status":"completed","output":` + output + `,"usage":` + usage + `}}`,
				} {
					var probe struct{ Type string }
					_ = json.Unmarshal([]byte(ev), &probe)
					fmt.Fprintf(w, "event: %s\ndata: %s\n\n", probe.Type, strings.ReplaceAll(ev, "\n", ""))
				}
				return
			}
			fmt.Fprintf(w, `{"id":"resp_1","status":"completed","output":%s,"usage":%s}`, output, usage)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

// someTools 是对话时 Agent 会带上的工具（随便一个即可）。
var someTools = model.WithTools([]*schema.ToolInfo{pingTool})

func hi() []*schema.Message { return []*schema.Message{schema.UserMessage("hi")} }

// saveOldProfile 模拟升级前就保存了的配置：直接写库，再“重启”服务读出来。
func saveOldProfile(t *testing.T, row profileRow) (*Service, profileRow) {
	t.Helper()
	db, dir := openTestDB(t)
	newTestService(t, db, dir) // 先启动一次，建好默认模型
	seal, err := secretbox.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	row.APIKeyCipher, _ = seal.Seal(testKey)
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	return newTestService(t, db, dir), row
}

func TestSaveAdjustsLunaByTurningReasoningOff(t *testing.T) {
	ctx := context.Background()
	fake := newFakeOpenAIPlatform(t)
	db, dir := openTestDB(t)
	service := newTestService(t, db, dir)
	req := Request{Provider: ProviderCustom, BaseURL: fake.server.URL + "/v1", Model: "gpt-6-luna", APIKey: testKey}

	// 测试连接：带工具的测试碰到限制，关推理后通过，并把新设置告诉页面（不保存）。
	result := service.Test(ctx, req)
	if !result.OK || result.Adjusted == "" || result.ExtraFields["reasoning_effort"] != "none" || result.API != "chat" {
		t.Fatalf("测试连接应关推理后通过，得到 %+v", result)
	}

	// 新增：保存的就是调整后的设置，之后对话不再碰到限制。
	view, err := service.Create(ctx, req)
	if err != nil {
		t.Fatalf("新增应自动调整后保存成功: %v", err)
	}
	var row profileRow
	db.First(&row, view.ID)
	if row.ExtraFields["reasoning_effort"] != "none" || row.API != "" {
		t.Fatalf("应保存关推理的设置，得到 %v %q", row.ExtraFields, row.API)
	}
	before := fake.rejected.Load()
	if _, err := service.Pick(view.ID).Model.Generate(ctx, hi(), someTools); err != nil {
		t.Fatalf("保存后带工具对话应直接成功: %v", err)
	}
	if fake.rejected.Load() != before || fake.responses.Load() != 0 {
		t.Fatal("保存后的配置不应再被拒，也不该用 Responses 接口")
	}
}

func TestSaveSwitchesSolToResponses(t *testing.T) {
	ctx := context.Background()
	fake := newFakeOpenAIPlatform(t)
	db, dir := openTestDB(t)
	service := newTestService(t, db, dir)

	// 关推理被拒后改走 Responses 接口；保存的配置里不留 reasoning_effort。
	view, err := service.Create(ctx, Request{Provider: ProviderCustom, BaseURL: fake.server.URL + "/v1", Model: "gpt-6.2-sol", APIKey: testKey})
	if err != nil {
		t.Fatalf("应自动改用 Responses 接口后保存成功: %v", err)
	}
	if view.API != APIResponses || view.ExtraFields["reasoning_effort"] != nil {
		t.Fatalf("应保存为 Responses 接口、不带 reasoning_effort，得到 %+v", view)
	}
	reply, err := service.Pick(view.ID).Model.Generate(ctx, hi(), someTools)
	if err != nil || reply.Content != "OK" || reply.ResponseMeta.Usage.PromptTokens != 12 {
		t.Fatalf("Responses 接口对话应成功并带用量，得到 %+v %v", reply, err)
	}
}

func TestRuntimeAdaptsOldLunaProfileAndPersists(t *testing.T) {
	ctx := context.Background()
	fake := newFakeOpenAIPlatform(t)
	service, row := saveOldProfile(t, profileRow{Provider: ProviderCustom, BaseURL: fake.server.URL + "/v1",
		Model: "gpt-6-luna", ExtraFields: map[string]any{"keep": "me"}})

	// 第一次对话：被拒一次 → 自动关推理 → 重试成功。
	reply, err := service.Pick(row.ID).Model.Generate(ctx, hi(), someTools)
	if err != nil || reply.Content != "OK" {
		t.Fatalf("对话中应自动调整后成功，得到 %v %v", reply, err)
	}
	if fake.rejected.Load() != 1 {
		t.Fatalf("应只被拒一次，实际 %d 次", fake.rejected.Load())
	}
	var saved profileRow
	service.db.First(&saved, row.ID)
	if saved.ExtraFields["reasoning_effort"] != "none" || saved.ExtraFields["keep"] != "me" {
		t.Fatalf("应把调整合并进原来的 extra_fields 并保存，得到 %v", saved.ExtraFields)
	}
	// 内存里的配置也换了：下一次对话（流式）不再被拒。
	stream, err := service.Pick(row.ID).Model.Stream(ctx, hi(), someTools)
	if err != nil {
		t.Fatalf("调整后流式对话应成功: %v", err)
	}
	stream.Close()
	if fake.rejected.Load() != 1 {
		t.Fatalf("调整后不应再被拒，实际被拒 %d 次", fake.rejected.Load())
	}
}

// 出过的问题：gpt-6.2-sol 被存成了 reasoning_effort=none，以后每次都报错。程序应能自己修回来。
func TestRuntimeRepairsBrokenSolSetting(t *testing.T) {
	ctx := context.Background()
	fake := newFakeOpenAIPlatform(t)
	service, row := saveOldProfile(t, profileRow{Provider: ProviderCustom, BaseURL: fake.server.URL + "/v1",
		Model: "gpt-6.2-sol", ExtraFields: map[string]any{"reasoning_effort": "none"}})

	stream, err := service.Pick(row.ID).Model.Stream(ctx, hi(), someTools)
	if err != nil {
		t.Fatalf("应自动修好（去掉 none → 改走 Responses）后成功: %v", err)
	}
	var text strings.Builder
	var last *schema.Message
	for {
		chunk, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("读流式输出失败: %v", err)
		}
		text.WriteString(chunk.Content)
		last = chunk
	}
	if text.String() != "OK" || last.ResponseMeta == nil || last.ResponseMeta.Usage.CompletionTokens != 3 {
		t.Fatalf("流式输出应拼成 OK 且最后一块带用量，得到 %q %+v", text.String(), last)
	}
	var saved profileRow
	service.db.First(&saved, row.ID)
	if saved.API != APIResponses || saved.ExtraFields["reasoning_effort"] != nil {
		t.Fatalf("修好的设置应保存：Responses 接口、去掉 none，得到 %q %v", saved.API, saved.ExtraFields)
	}
}

// 自动调整也没修好时，不能把试过的设置存下来（先存后试会把配置存坏）。
func TestFailedAdjustmentIsNotSaved(t *testing.T) {
	ctx := context.Background()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		// 不管怎么改都报同一个错：既提示 none，又提示 Responses；Responses 接口也报这个错。
		fmt.Fprint(w, `{"error":{"message":"To use function tools, use /v1/responses or set reasoning_effort to 'none'."}}`)
	}))
	t.Cleanup(server.Close)
	service, row := saveOldProfile(t, profileRow{Provider: ProviderCustom, BaseURL: server.URL + "/v1", Model: "m"})

	if _, err := service.Pick(row.ID).Model.Generate(ctx, hi(), someTools); err == nil {
		t.Fatal("修不好时应照常报错")
	}
	var saved profileRow
	service.db.First(&saved, row.ID)
	if saved.API != "" || len(saved.ExtraFields) != 0 {
		t.Fatalf("没修好时不应保存任何调整，得到 %q %v", saved.API, saved.ExtraFields)
	}
}

func TestUnknownErrorsAreNotRetried(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"This model does not support tools"}}`)
	}))
	t.Cleanup(server.Close)
	db, dir := openTestDB(t)
	service := newTestService(t, db, dir)

	result := service.Test(context.Background(), Request{Provider: ProviderCustom, BaseURL: server.URL + "/v1", Model: "m", APIKey: testKey})
	if result.OK || calls.Load() != 1 {
		t.Fatalf("不认识的报错不应重试，得到 %+v，请求 %d 次", result, calls.Load())
	}
	if !strings.Contains(result.Error, "不支持工具调用") {
		t.Fatalf("和工具有关的报错应补充说明，得到 %q", result.Error)
	}
}
