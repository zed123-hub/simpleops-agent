package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
)

// lookupTool 是一个最简单的工具：返回固定的主机名。
type lookupTool struct{}

func (lookupTool) Info(context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: "lookup", Desc: "查主机列表",
		ParamsOneOf: schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{})}, nil
}

func (lookupTool) InvokableRun(context.Context, string, ...tool.Option) (string, error) {
	return "vm-01", nil
}

// 用真正的 Eino Agent 走一遍“调用工具 → 拿到结果 → 回答”，确认 Responses 客户端和 Agent 配合得上：
// 第二次请求里要带回上一步的推理内容、工具调用和工具结果（call_id 对得上）。流式和非流式各跑一次。
func TestResponsesModelInAgentToolLoop(t *testing.T) {
	for _, streaming := range []bool{true, false} {
		t.Run(fmt.Sprintf("streaming=%v", streaming), func(t *testing.T) {
			var calls, goodSecondRequest atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Input  []map[string]any `json:"input"`
					Stream bool             `json:"stream"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				var resp string
				if calls.Add(1) == 1 {
					resp = `{"status":"completed","output":[
						{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"enc-1"},
						{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup","arguments":"{}"}],
						"usage":{"input_tokens":50,"output_tokens":10,"total_tokens":60}}`
				} else {
					var kinds []string
					for _, item := range body.Input {
						kind, _ := item["type"].(string)
						if kind == "" {
							kind, _ = item["role"].(string)
						}
						kinds = append(kinds, kind)
						if kind == "function_call_output" && item["call_id"] == "call_1" && item["output"] == "vm-01" {
							goodSecondRequest.Add(1)
						}
						if kind == "reasoning" && item["encrypted_content"] == "enc-1" {
							goodSecondRequest.Add(1)
						}
					}
					t.Logf("第二次请求的 input：%v", kinds)
					resp = `{"status":"completed","output":[
						{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"有一台：vm-01"}]}],
						"usage":{"input_tokens":80,"output_tokens":8,"total_tokens":88}}`
				}
				resp = strings.Join(strings.Fields(resp), " ")
				if body.Stream {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":%s}\n\n", resp)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, resp)
			}))
			t.Cleanup(server.Close)

			ctx := context.Background()
			agent, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
				Name: "t", Description: "t", Instruction: "你是运维助手",
				Model:       newResponsesModel(server.URL+"/v1", "k", "gpt-6.2-sol", http.DefaultClient, nil),
				ToolsConfig: adk.ToolsConfig{ToolsNodeConfig: compose.ToolsNodeConfig{Tools: []tool.BaseTool{lookupTool{}}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			events := adk.NewRunner(ctx, adk.RunnerConfig{Agent: agent, EnableStreaming: streaming}).
				Run(ctx, []*schema.Message{schema.UserMessage("有哪些服务器？")})
			var answer string
			for {
				ev, ok := events.Next()
				if !ok {
					break
				}
				if ev.Err != nil {
					t.Fatalf("Agent 出错: %v", ev.Err)
				}
				if ev.Output == nil || ev.Output.MessageOutput == nil || ev.Output.MessageOutput.Role != schema.Assistant {
					continue
				}
				msg, err := ev.Output.MessageOutput.GetMessage()
				if err != nil {
					t.Fatal(err)
				}
				if len(msg.ToolCalls) == 0 {
					answer = msg.Content
				}
			}
			if answer != "有一台：vm-01" || calls.Load() != 2 {
				t.Fatalf("应调用一次工具后回答，得到 %q（请求 %d 次）", answer, calls.Load())
			}
			if goodSecondRequest.Load() != 2 {
				t.Fatalf("第二次请求应带回推理内容和对得上的工具结果（命中 %d/2）", goodSecondRequest.Load())
			}
		})
	}
}
