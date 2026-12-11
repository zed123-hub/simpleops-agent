package llm

// 开源模型常见的两种输出问题，在这里统一处理（只包在本地模型和“其它兼容接口”外面，云端厂商不经过这里）：
//
//  1. 思考过程写在正文里：Qwen3、DeepSeek-R1 一类会先输出 <think>……</think> 再给答复。
//     服务开了推理解析时会单独放在 reasoning_content 里，没开时就混在正文里，页面上会把整段思考当成答复显示。
//     这里把它挪到 ReasoningContent，不算答复。
//  2. 工具调用写在正文里：模型按 Hermes / Qwen 的格式输出了 <tool_call>{"name": …, "arguments": …}</tool_call>，
//     但服务没解析出来（没配解析器、小模型格式写得不太规整），或者整段正文就是一个 {"name": …, "arguments": …}。
//     name 是本轮提供的工具时，转成真正的工具调用；不是的话原样当正文，不猜。
//
// 流式输出时边收边判断：普通文字照常往外推；碰到 <think> 就把后面的内容当思考过程，碰到 <tool_call>
// （或者正文一开头就是 { ）就先存着，等模型说完再解析。可能是标记开头的几个字符（例如末尾的“<to”）会稍微等一下。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

const (
	thinkOpen     = "<think>"
	thinkClose    = "</think>"
	toolCallOpen  = "<tool_call>"
	toolCallClose = "</tool_call>"
)

// localCompatModel 见文件开头的说明。
type localCompatModel struct {
	inner model.ToolCallingChatModel
	// bound 是通过 WithTools 方法绑定的工具；Agent 通常通过调用参数 model.WithTools 传，两处都要看。
	bound []*schema.ToolInfo
}

func newLocalCompat(inner model.ToolCallingChatModel) model.ToolCallingChatModel {
	return &localCompatModel{inner: inner}
}

// Generate 实现 model.BaseChatModel。
func (m *localCompatModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	out, err := m.inner.Generate(ctx, input, opts...)
	if err != nil || out == nil {
		return out, err
	}
	fixAssistant(out, m.toolNames(opts))
	return out, nil
}

// Stream 实现 model.BaseChatModel。
func (m *localCompatModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	in, err := m.inner.Stream(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	out, w := schema.Pipe[*schema.Message](8)
	go func() {
		defer in.Close()
		defer w.Close()
		f := &streamFixer{names: m.toolNames(opts)}
		for {
			chunk, err := in.Recv()
			if errors.Is(err, io.EOF) {
				if last := f.finish(); last != nil {
					w.Send(last, nil)
				}
				return
			}
			if err != nil {
				w.Send(nil, err)
				return
			}
			if w.Send(f.push(chunk), nil) {
				return // 读的一方已经关闭（例如用户点了停止）
			}
		}
	}()
	return out, nil
}

// WithTools 实现 model.ToolCallingChatModel。
func (m *localCompatModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	bound, err := m.inner.WithTools(tools)
	if err != nil {
		return nil, err
	}
	return &localCompatModel{inner: bound, bound: tools}, nil
}

// toolNames 是本轮可以调用的工具名。
func (m *localCompatModel) toolNames(opts []model.Option) map[string]bool {
	names := map[string]bool{}
	for _, t := range m.bound {
		names[t.Name] = true
	}
	for _, t := range model.GetCommonOptions(&model.Options{}, opts...).Tools {
		if t != nil {
			names[t.Name] = true
		}
	}
	return names
}

// fixAssistant 处理一条完整的模型输出（非流式）。
func fixAssistant(msg *schema.Message, names map[string]bool) {
	content, reasoning := splitThink(msg.Content)
	if reasoning != "" && msg.ReasoningContent == "" {
		msg.ReasoningContent = reasoning
	}
	msg.Content = content
	if len(msg.ToolCalls) > 0 {
		return
	}
	if calls, before, ok := parseTextToolCalls(content, names); ok {
		msg.ToolCalls, msg.Content = calls, before
	}
}

// splitThink 把正文里的 <think>……</think> 拿出来。也处理“开头的 <think> 被模板吃掉了、只剩 </think>”的情况。
func splitThink(content string) (answer, reasoning string) {
	var thoughts []string
	for {
		i := strings.Index(content, thinkOpen)
		if i < 0 {
			break
		}
		rest := content[i+len(thinkOpen):]
		j := strings.Index(rest, thinkClose)
		if j < 0 { // 没有结束标记：后面全是思考过程
			thoughts = append(thoughts, strings.TrimSpace(rest))
			content = content[:i]
			break
		}
		thoughts = append(thoughts, strings.TrimSpace(rest[:j]))
		content = content[:i] + rest[j+len(thinkClose):]
	}
	if i := strings.Index(content, thinkClose); i >= 0 && len(thoughts) == 0 {
		thoughts = append(thoughts, strings.TrimSpace(content[:i]))
		content = content[i+len(thinkClose):]
	}
	return strings.TrimSpace(content), strings.TrimSpace(strings.Join(thoughts, "\n\n"))
}

// textToolCall 是模型写在正文里的一个工具调用。arguments 有的模型写成对象，有的写成字符串。
type textToolCall struct {
	Name       string          `json:"name"`
	Arguments  json.RawMessage `json:"arguments"`
	Parameters json.RawMessage `json:"parameters"`
}

// parseTextToolCalls 从正文里认出工具调用。返回工具调用、它们前面的文字。
// 只要有一个认不出来（格式不对、不是本轮的工具），就当作没有工具调用，正文原样保留。
func parseTextToolCalls(content string, names map[string]bool) ([]schema.ToolCall, string, bool) {
	if len(names) == 0 {
		return nil, "", false
	}
	var bodies []string
	before, bare := "", false
	if i := strings.Index(content, toolCallOpen); i >= 0 {
		before = strings.TrimSpace(content[:i])
		rest := content[i:]
		for strings.HasPrefix(rest, toolCallOpen) {
			rest = rest[len(toolCallOpen):]
			j := strings.Index(rest, toolCallClose)
			if j < 0 { // 最后一个没写结束标记
				bodies = append(bodies, rest)
				rest = ""
				break
			}
			bodies = append(bodies, rest[:j])
			rest = strings.TrimSpace(rest[j+len(toolCallClose):])
		}
		if strings.TrimSpace(rest) != "" && !strings.HasPrefix(rest, toolCallOpen) {
			// 工具调用后面还有别的文字：可能是在举例说明格式，不当真。
			return nil, "", false
		}
	} else {
		trimmed := stripFence(strings.TrimSpace(content))
		if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
			return nil, "", false
		}
		bodies, bare = []string{trimmed}, true
	}
	calls := make([]schema.ToolCall, 0, len(bodies))
	for i, body := range bodies {
		var tc textToolCall
		if err := json.Unmarshal([]byte(stripFence(strings.TrimSpace(body))), &tc); err != nil || !names[tc.Name] {
			return nil, "", false
		}
		args := tc.Arguments
		if len(args) == 0 {
			args = tc.Parameters
		}
		if bare && len(args) == 0 {
			return nil, "", false // 没有 <tool_call> 标记时要求写明参数，免得把普通 JSON 答复当成工具调用
		}
		arguments := "{}"
		if len(args) > 0 && string(args) != "null" {
			var s string
			if json.Unmarshal(args, &s) == nil { // 写成了字符串
				arguments = s
			} else {
				arguments = string(args)
			}
		}
		if !json.Valid([]byte(arguments)) {
			return nil, "", false
		}
		index := i
		calls = append(calls, schema.ToolCall{
			Index: &index, ID: textCallID(i), Type: "function",
			Function: schema.FunctionCall{Name: tc.Name, Arguments: arguments},
		})
	}
	return calls, before, len(calls) > 0
}

// stripFence 去掉 ```json …``` 代码块包装。
func stripFence(s string) string {
	if !strings.HasPrefix(s, "```") || !strings.HasSuffix(s, "```") || len(s) < 6 {
		return s
	}
	s = strings.TrimSuffix(strings.TrimPrefix(s, "```"), "```")
	if nl := strings.IndexByte(s, '\n'); nl >= 0 && !strings.Contains(s[:nl], "{") {
		s = s[nl+1:] // 去掉语言标记那一行
	}
	return strings.TrimSpace(s)
}

// textCallID 给认出来的工具调用编一个 ID（工具结果要靠它对应回去）。
func textCallID(i int) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("call_text_%s_%d", hex.EncodeToString(b), i)
}

// —— 流式 ——

type fixMode int

const (
	modeText    fixMode = iota // 普通文字
	modeThink                  // 在 <think> 里
	modeCapture                // 可能是工具调用：先存着，说完再解析
	modeNative                 // 服务已经给出了真正的工具调用：之后原样转发
)

// streamFixer 是流式输出的状态。
type streamFixer struct {
	names    map[string]bool
	mode     fixMode
	pending  string // 还没决定怎么处理的文字（可能是标记的开头）
	captured strings.Builder
	started  bool // 已经推出过非空白的文字
}

// push 处理一个分片，返回要往外推的分片（正文可能被扣下一部分、思考过程挪到 ReasoningContent）。
func (f *streamFixer) push(chunk *schema.Message) *schema.Message {
	if chunk == nil {
		return chunk
	}
	if f.mode == modeNative {
		return chunk
	}
	if len(chunk.ToolCalls) > 0 { // 服务自己解析出了工具调用：扣着的文字放回去，之后不再处理
		out := *chunk
		out.Content = f.pending + f.captured.String() + chunk.Content
		f.pending, f.mode = "", modeNative
		f.captured.Reset()
		return &out
	}
	out := *chunk
	text, reasoning := f.feed(chunk.Content)
	out.Content = text
	if reasoning != "" {
		out.ReasoningContent += reasoning
	}
	return &out
}

// feed 处理一段新文字，返回可以推出去的正文和思考过程。
func (f *streamFixer) feed(s string) (text, reasoning string) {
	f.pending += s
	var tb, rb strings.Builder
	for f.pending != "" {
		switch f.mode {
		case modeCapture:
			f.captured.WriteString(f.pending)
			f.pending = ""
		case modeThink:
			if i := strings.Index(f.pending, thinkClose); i >= 0 {
				rb.WriteString(f.pending[:i])
				f.pending = f.pending[i+len(thinkClose):]
				f.mode = modeText
				continue
			}
			keep := partialSuffix(f.pending, thinkClose)
			rb.WriteString(f.pending[:len(f.pending)-keep])
			f.pending = f.pending[len(f.pending)-keep:]
			return f.emit(&tb), rb.String()
		default: // modeText
			if !f.started && tb.Len() == 0 {
				lead := strings.TrimLeft(f.pending, " \t\r\n")
				if lead == "" {
					return "", rb.String() // 只有空白：等后面的内容
				}
				if strings.HasPrefix(lead, "{") || strings.HasPrefix(lead, "```json") || strings.HasPrefix(lead, "```\n{") {
					f.mode = modeCapture // 一开头就是 JSON：可能是整段写成 JSON 的工具调用
					continue
				}
				if isPrefix(lead, "```json") || isPrefix(lead, "```\n{") {
					return "", rb.String() // 还看不出来，等下一个分片
				}
			}
			ti, ci := strings.Index(f.pending, thinkOpen), strings.Index(f.pending, toolCallOpen)
			switch {
			case ti >= 0 && (ci < 0 || ti < ci):
				tb.WriteString(f.pending[:ti])
				f.pending = f.pending[ti+len(thinkOpen):]
				f.mode = modeThink
			case ci >= 0:
				tb.WriteString(f.pending[:ci])
				f.captured.WriteString(f.pending[ci:])
				f.pending = ""
				f.mode = modeCapture
			default:
				keep := max(partialSuffix(f.pending, thinkOpen), partialSuffix(f.pending, toolCallOpen))
				tb.WriteString(f.pending[:len(f.pending)-keep])
				f.pending = f.pending[len(f.pending)-keep:]
				return f.emit(&tb), rb.String()
			}
		}
	}
	return f.emit(&tb), rb.String()
}

// emit 取出要推出去的正文；第一段正文去掉开头的空白（思考过程后面常跟着几个换行）。
func (f *streamFixer) emit(tb *strings.Builder) string {
	s := tb.String()
	if !f.started {
		s = strings.TrimLeft(s, " \t\r\n")
		if s != "" {
			f.started = true
		}
	}
	return s
}

// finish 在模型说完时调用：解析存着的内容，返回最后一个分片（没有要补的就返回 nil）。
func (f *streamFixer) finish() *schema.Message {
	switch f.mode {
	case modeNative:
		return nil
	case modeThink:
		if f.pending == "" {
			return nil
		}
		return &schema.Message{Role: schema.Assistant, ReasoningContent: f.pending}
	case modeCapture:
		raw := f.captured.String() + f.pending
		if calls, _, ok := parseTextToolCalls(raw, f.names); ok {
			return &schema.Message{Role: schema.Assistant, ToolCalls: calls}
		}
		text := raw
		if !f.started {
			text = strings.TrimLeft(text, " \t\r\n")
		}
		return &schema.Message{Role: schema.Assistant, Content: text}
	default:
		if f.pending == "" {
			return nil
		}
		return &schema.Message{Role: schema.Assistant, Content: f.pending}
	}
}

// partialSuffix 返回 s 末尾有几个字符可能是 marker 的开头（例如 s 以“<to”结尾、marker 是“<tool_call>”时返回 3）。
func partialSuffix(s, marker string) int {
	for n := min(len(marker)-1, len(s)); n > 0; n-- {
		if strings.HasSuffix(s, marker[:n]) {
			return n
		}
	}
	return 0
}

// isPrefix 判断 s 是不是 full 的开头（还没说完）。
func isPrefix(s, full string) bool {
	return len(s) < len(full) && strings.HasPrefix(full, s)
}
