package llm

// OpenAI Responses 接口（POST {base_url}/responses）的模型客户端。
//
// 为什么需要它？大部分厂商只提供 Chat Completions（/chat/completions），我们默认也用它。
// 但 OpenAI 的部分新模型（例如 gpt-6.2 系列）在 Chat Completions 里不支持“推理 + 工具调用”同时用，
// 也不允许关掉推理（reasoning_effort 不接受 none），只能走 Responses 接口。Agent 每次提问都要用工具，
// 所以这类模型必须用这个客户端。程序碰到对应报错时会自动切换（见 compat.go），一般不用手工选。
//
// 只实现 Agent 用到的部分：文字输入输出、函数工具、流式输出、token 用量。
// 不在 OpenAI 那边保存对话（store=false），每次把完整的对话发过去，和 Chat Completions 的用法一致。
// 推理内容以加密形式（reasoning.encrypted_content）带回下一次请求，模型在多步调用工具时能接着上一步的思路。
//
// 接口说明：https://developers.openai.com/api/reference/resources/responses/methods/create

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// APIResponses 是模型配置里“用 Responses 接口”的取值；空字符串表示 Chat Completions。
const APIResponses = "responses"

// reasoningExtraKey 是模型输出消息 Extra 里存推理内容的键（值是每个推理条目的原始 JSON）。
const reasoningExtraKey = "openai_responses_reasoning"

// responsesModel 实现 model.ToolCallingChatModel。
type responsesModel struct {
	client  *http.Client
	baseURL string
	apiKey  string
	model   string
	// extra 是这个模型的附加参数，原样放进请求；reasoning_effort 会换成 Responses 的写法 reasoning.effort。
	extra map[string]any
	tools []*schema.ToolInfo // 用 WithTools 方法绑定的工具（Agent 一般用调用参数传）
}

// client 由 Service.build 传入（newModelHTTPClient：按“多久没有输出”判断超时，不限总时长）。
func newResponsesModel(baseURL, apiKey, modelID string, client *http.Client, extra map[string]any) *responsesModel {
	return &responsesModel{
		client: client, baseURL: baseURL, apiKey: apiKey, model: modelID, extra: extra,
	}
}

// WithTools 返回绑定了工具的副本。
func (m *responsesModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	c := *m
	c.tools = tools
	return &c, nil
}

// Generate 一次拿到完整输出。
func (m *responsesModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	resp, err := m.post(ctx, input, opts, false)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var body responsesBody
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("解析 Responses 接口返回失败: %w", err)
	}
	return body.toMessage(true)
}

// Stream 边生成边返回：文字一段段推出来，工具调用、用量和推理内容放在最后一块。
// 建立连接时的报错（例如 HTTP 400）直接返回，方便调用方自动适配后重试。
func (m *responsesModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	resp, err := m.post(ctx, input, opts, true)
	if err != nil {
		return nil, err
	}
	reader, writer := schema.Pipe[*schema.Message](16)
	go func() {
		defer resp.Body.Close()
		defer writer.Close()
		if err := readResponsesStream(resp.Body, writer); err != nil {
			writer.Send(nil, err)
		}
	}()
	return reader, nil
}

// post 组装请求并发出去。HTTP 状态不是 2xx 时读出厂商的报错返回。
func (m *responsesModel) post(ctx context.Context, input []*schema.Message, opts []model.Option, stream bool) (*http.Response, error) {
	options := model.GetCommonOptions(&model.Options{Tools: m.tools}, opts...)
	payload, err := m.buildRequest(input, options, stream)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.baseURL+"/responses", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+m.apiKey)
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		msg := strings.TrimSpace(string(raw))
		if json.Unmarshal(raw, &e) == nil && e.Error.Message != "" {
			msg = e.Error.Message
		}
		// 和 Chat Completions 客户端的报错格式保持一致，自动适配（compat.go）按报错原文匹配。
		return nil, fmt.Errorf("status code: %d, message: %s", resp.StatusCode, msg)
	}
	return resp, nil
}

// buildRequest 把对话转成 Responses 接口的请求体。
func (m *responsesModel) buildRequest(input []*schema.Message, options *model.Options, stream bool) (map[string]any, error) {
	payload := make(map[string]any, len(m.extra)+8)
	for k, v := range m.extra {
		payload[k] = v
	}
	// Chat Completions 的 reasoning_effort 在 Responses 里写成 reasoning: {effort: …}。
	if effort, ok := payload["reasoning_effort"]; ok {
		delete(payload, "reasoning_effort")
		payload["reasoning"] = map[string]any{"effort": effort}
	}
	items, err := toResponsesInput(input)
	if err != nil {
		return nil, err
	}
	payload["model"] = m.model
	payload["input"] = items
	payload["store"] = false
	payload["include"] = []string{"reasoning.encrypted_content"}
	if stream {
		payload["stream"] = true
	}
	if options.MaxTokens != nil {
		payload["max_output_tokens"] = *options.MaxTokens
	}
	if len(options.Tools) > 0 {
		tools := make([]map[string]any, 0, len(options.Tools))
		for _, t := range options.Tools {
			params := any(map[string]any{"type": "object", "properties": map[string]any{}})
			if t.ParamsOneOf != nil {
				js, err := t.ParamsOneOf.ToJSONSchema()
				if err != nil {
					return nil, fmt.Errorf("工具 %s 的参数定义有误: %w", t.Name, err)
				}
				if js != nil {
					params = js
				}
			}
			tools = append(tools, map[string]any{
				"type": "function", "name": t.Name, "description": t.Desc, "parameters": params, "strict": false,
			})
		}
		payload["tools"] = tools
		if choice := responsesToolChoice(options); choice != nil {
			payload["tool_choice"] = choice
		}
	}
	return payload, nil
}

// responsesToolChoice 把 Eino 的 tool_choice 写成 Responses 接口的格式（有迹象时第一步强制查知识库）。
// 指定一个工具是 {"type": "function", "name": …}；没指定时不写，接口默认 auto。
func responsesToolChoice(options *model.Options) any {
	if options.ToolChoice == nil {
		return nil
	}
	switch *options.ToolChoice {
	case schema.ToolChoiceForbidden:
		return "none"
	case schema.ToolChoiceForced:
		if len(options.AllowedToolNames) == 1 {
			return map[string]any{"type": "function", "name": options.AllowedToolNames[0]}
		}
		return "required"
	}
	return nil
}

// toResponsesInput 把 Eino 的消息列表转成 Responses 的 input 条目：
// 系统/用户/助手文字是普通消息；助手调用工具是 function_call；工具结果是 function_call_output（靠 call_id 对应）。
func toResponsesInput(messages []*schema.Message) ([]any, error) {
	items := make([]any, 0, len(messages)+4)
	for _, msg := range messages {
		switch msg.Role {
		case schema.System, schema.User:
			items = append(items, map[string]any{"role": string(msg.Role), "content": msg.Content})
		case schema.Assistant:
			// 推理条目放在最前面（和模型输出时的顺序一致），原样带回。
			if raws, ok := msg.Extra[reasoningExtraKey].([]string); ok {
				for _, raw := range raws {
					items = append(items, json.RawMessage(raw))
				}
			}
			if msg.Content != "" {
				items = append(items, map[string]any{"role": "assistant", "content": msg.Content})
			}
			for _, tc := range msg.ToolCalls {
				args := tc.Function.Arguments
				if args == "" {
					args = "{}"
				}
				items = append(items, map[string]any{
					"type": "function_call", "call_id": tc.ID, "name": tc.Function.Name, "arguments": args,
				})
			}
		case schema.Tool:
			if msg.ToolCallID == "" {
				return nil, errors.New("工具结果缺少 tool_call_id")
			}
			items = append(items, map[string]any{"type": "function_call_output", "call_id": msg.ToolCallID, "output": msg.Content})
		default:
			return nil, fmt.Errorf("不支持的消息角色 %q", msg.Role)
		}
	}
	return items, nil
}

// responsesBody 是 Responses 接口返回的响应（只取用得到的字段）。
type responsesBody struct {
	Status string            `json:"status"`
	Output []json.RawMessage `json:"output"`
	Usage  *struct {
		InputTokens        int `json:"input_tokens"`
		OutputTokens       int `json:"output_tokens"`
		TotalTokens        int `json:"total_tokens"`
		InputTokensDetails struct {
			CachedTokens int `json:"cached_tokens"` // 从提示词缓存读的输入
		} `json:"input_tokens_details"`
	} `json:"usage"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
}

// responsesItem 是 output 里的一个条目。
type responsesItem struct {
	Type    string `json:"type"`
	Content []struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Refusal string `json:"refusal"`
	} `json:"content"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// toMessage 转成 Eino 的助手消息。withText 为 false 时不带文字（流式时文字已经一段段推过了）。
func (b *responsesBody) toMessage(withText bool) (*schema.Message, error) {
	if b.Status == "failed" && b.Error != nil {
		return nil, fmt.Errorf("模型返回失败: %s", b.Error.Message)
	}
	msg := &schema.Message{Role: schema.Assistant}
	var text strings.Builder
	var reasoning []string
	for _, raw := range b.Output {
		var item responsesItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, fmt.Errorf("解析模型输出失败: %w", err)
		}
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				switch part.Type {
				case "output_text":
					text.WriteString(part.Text)
				case "refusal":
					text.WriteString(part.Refusal)
				}
			}
		case "function_call":
			index := len(msg.ToolCalls)
			msg.ToolCalls = append(msg.ToolCalls, schema.ToolCall{
				Index: &index, ID: item.CallID, Type: "function",
				Function: schema.FunctionCall{Name: item.Name, Arguments: item.Arguments},
			})
		case "reasoning":
			reasoning = append(reasoning, string(raw))
		}
	}
	if withText {
		msg.Content = text.String()
	}
	if len(reasoning) > 0 {
		msg.Extra = map[string]any{reasoningExtraKey: reasoning}
	}
	finish := "stop"
	switch {
	case len(msg.ToolCalls) > 0:
		finish = "tool_calls"
	case b.Status == "incomplete" && b.IncompleteDetails != nil:
		finish = b.IncompleteDetails.Reason // 例如 max_output_tokens
	}
	msg.ResponseMeta = &schema.ResponseMeta{FinishReason: finish}
	if b.Usage != nil {
		msg.ResponseMeta.Usage = &schema.TokenUsage{
			PromptTokens: b.Usage.InputTokens, CompletionTokens: b.Usage.OutputTokens, TotalTokens: b.Usage.TotalTokens,
			PromptTokenDetails: schema.PromptTokenDetails{CachedTokens: b.Usage.InputTokensDetails.CachedTokens},
		}
	}
	return msg, nil
}

// readResponsesStream 读 Responses 的流式输出（SSE，每条 data: 是一个带 type 的 JSON 事件）。
// 只关心三类事件：文字增量、结束（completed / incomplete，带完整响应）、失败（failed / error）。
func readResponsesStream(body io.Reader, writer *schema.StreamWriter[*schema.Message]) error {
	reader := bufio.NewReaderSize(body, 64<<10)
	sentText := false // 收到过文字增量没有：没有的话，结束事件里的完整文字要补发
	for {
		line, err := reader.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data != "" && data != "[DONE]" {
				done, perr := handleResponsesEvent(data, writer, &sentText)
				if perr != nil || done {
					return perr
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return errors.New("模型的流式输出提前结束了（没有收到结束事件）")
		}
		if err != nil {
			return fmt.Errorf("读取模型输出失败: %w", err)
		}
	}
}

// handleResponsesEvent 处理一个事件。返回 true 表示输出已经结束。
func handleResponsesEvent(data string, writer *schema.StreamWriter[*schema.Message], sentText *bool) (bool, error) {
	var ev struct {
		Type     string         `json:"type"`
		Delta    string         `json:"delta"`
		Message  string         `json:"message"`
		Response *responsesBody `json:"response"`
	}
	if err := json.Unmarshal([]byte(data), &ev); err != nil {
		return false, nil // 认不出的事件跳过，不影响整体
	}
	switch ev.Type {
	case "response.output_text.delta", "response.refusal.delta":
		if ev.Delta != "" {
			writer.Send(&schema.Message{Role: schema.Assistant, Content: ev.Delta}, nil)
			*sentText = true
		}
	case "response.completed", "response.incomplete":
		if ev.Response == nil {
			return true, errors.New("结束事件里没有响应内容")
		}
		final, err := ev.Response.toMessage(!*sentText)
		if err != nil {
			return true, err
		}
		writer.Send(final, nil)
		return true, nil
	case "response.failed":
		if ev.Response != nil && ev.Response.Error != nil {
			return true, fmt.Errorf("模型返回失败: %s", ev.Response.Error.Message)
		}
		return true, errors.New("模型返回失败")
	case "error":
		return true, fmt.Errorf("模型返回错误: %s", ev.Message)
	}
	return false, nil
}
